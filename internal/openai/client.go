// Package openai is a small client for the OpenAI REST API (embeddings and
// chat completions) built on net/http.
//
// The client retries rate limits (429), server errors (5xx), timeouts and
// network failures with exponential back-off and jitter, honoring the
// Retry-After header. Authentication, quota and validation errors are
// returned at once. Errors wrap one of the kinds in errors.go.
//
// The API key is only ever sent in the Authorization header; it is never
// logged or included in errors. Request content is never logged either.
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the public OpenAI API root.
const DefaultBaseURL = "https://api.openai.com/v1"

// maxResponseBytes bounds a response body. A batch of 2048 embeddings with
// 2000 dimensions in JSON stays well below this.
const maxResponseBytes = 128 << 20

// Options configure a Client. Zero values select the defaults noted.
type Options struct {
	APIKey string
	// BaseURL defaults to DefaultBaseURL.
	BaseURL string
	// Timeout bounds one HTTP attempt (default 60s).
	Timeout time.Duration
	// MaxRetries is the number of retries after the first attempt. Use
	// NoRetries for none; 0 selects the default of 3.
	MaxRetries int
	// InitialBackoff (default 1s) doubles after every attempt up to
	// MaxBackoff (default 30s). Half of each delay is random jitter.
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	// MaxRetryAfter is the longest Retry-After delay the client waits
	// for (default 60s). A longer one ends the retries and the error is
	// returned with APIError.RetryAfter set.
	MaxRetryAfter time.Duration
	// MaxBatchInputs and MaxBatchTokens limit one embeddings request
	// (defaults 2048 inputs and 250,000 estimated tokens).
	MaxBatchInputs int
	MaxBatchTokens int
	// HTTPClient defaults to a client without its own timeout (Timeout
	// is applied per attempt through the request context).
	HTTPClient *http.Client
	Logger     *slog.Logger
	// Sleep waits between retries; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// Jitter returns a number in [0, 1); tests replace it.
	Jitter func() float64
}

// NoRetries disables retries when used as Options.MaxRetries.
const NoRetries = -1

// Client calls the OpenAI API. It is safe for concurrent use.
type Client struct {
	key     string
	base    string
	opts    Options
	http    *http.Client
	logger  *slog.Logger
	sleep   func(ctx context.Context, d time.Duration) error
	jitter  func() float64
	retries int
}

// New validates the options and returns a client. It returns
// ErrNotConfigured when no API key is given.
func New(o Options) (*Client, error) {
	if strings.TrimSpace(o.APIKey) == "" {
		return nil, ErrNotConfigured
	}
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	u, err := url.Parse(o.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("openai: invalid base URL %q", o.BaseURL)
	}
	if o.Timeout <= 0 {
		o.Timeout = 60 * time.Second
	}
	retries := o.MaxRetries
	switch {
	case retries == 0:
		retries = 3
	case retries < 0:
		retries = 0
	}
	if o.InitialBackoff <= 0 {
		o.InitialBackoff = time.Second
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = 30 * time.Second
	}
	if o.MaxRetryAfter <= 0 {
		o.MaxRetryAfter = 60 * time.Second
	}
	if o.MaxBatchInputs <= 0 || o.MaxBatchInputs > 2048 {
		o.MaxBatchInputs = 2048
	}
	if o.MaxBatchTokens <= 0 {
		o.MaxBatchTokens = 250_000
	}
	c := &Client{key: o.APIKey, base: strings.TrimRight(o.BaseURL, "/"), opts: o,
		http: o.HTTPClient, logger: o.Logger, sleep: o.Sleep, jitter: o.Jitter, retries: retries}
	if c.http == nil {
		c.http = &http.Client{}
	}
	if c.logger == nil {
		c.logger = slog.New(slog.DiscardHandler)
	}
	if c.sleep == nil {
		c.sleep = sleepContext
	}
	if c.jitter == nil {
		c.jitter = rand.Float64
	}
	return c, nil
}

// MaxRetries returns the number of retries after a first attempt.
func (c *Client) MaxRetries() int { return c.retries }

// WorstCaseDuration is the longest one call can take, with every retry
// timing out and waiting the longest back-off. Callers use it to decide
// when work is abandoned.
func (c *Client) WorstCaseDuration() time.Duration {
	wait := max(c.opts.MaxBackoff, c.opts.MaxRetryAfter)
	return time.Duration(c.retries+1)*c.opts.Timeout + time.Duration(c.retries)*wait
}

// Usage is the token count the API reports for a request.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Add returns the sum of two usages.
func (u Usage) Add(o Usage) Usage {
	return Usage{u.PromptTokens + o.PromptTokens, u.CompletionTokens + o.CompletionTokens, u.TotalTokens + o.TotalTokens}
}

// post sends body as JSON to path and decodes a successful response into
// out, retrying temporary failures.
func (c *Client) post(ctx context.Context, path string, body, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("openai: encode request: %w", err)
	}
	for attempt := 0; ; attempt++ {
		err := c.attempt(ctx, path, payload, out)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !Retryable(err) || attempt >= c.retries {
			return err
		}
		delay := c.backoff(attempt)
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
			if apiErr.RetryAfter > c.opts.MaxRetryAfter {
				return err
			}
			delay = apiErr.RetryAfter
		}
		c.logger.WarnContext(ctx, "openai request failed; retrying", "path", path,
			"attempt", attempt+1, "delay_ms", delay.Milliseconds(), "err", err)
		if err := c.sleep(ctx, delay); err != nil {
			return err
		}
	}
}

// backoff returns the delay before retry number attempt+1: exponential
// growth capped at MaxBackoff, with the upper half randomized so that
// many clients do not retry in lockstep.
func (c *Client) backoff(attempt int) time.Duration {
	d := c.opts.InitialBackoff << min(attempt, 20)
	if d <= 0 || d > c.opts.MaxBackoff {
		d = c.opts.MaxBackoff
	}
	return d/2 + time.Duration(c.jitter()*float64(d/2))
}

func (c *Client) attempt(ctx context.Context, path string, payload []byte, out any) error {
	actx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(actx, http.MethodPost, c.base+path, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("openai: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return c.transportError(ctx, actx, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return c.transportError(ctx, actx, err)
	}
	if len(data) > maxResponseBytes {
		return fmt.Errorf("%w: response larger than %d bytes", ErrBadResponse, maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return c.apiError(resp, data)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%w: decode %s response: %v", ErrBadResponse, path, err)
	}
	return nil
}

// transportError classifies a failed round trip. The URL in *url.Error is
// fine to keep (it holds no key), but the error is rebuilt anyway so no
// request detail can leak through wrapping.
func (c *Client) transportError(ctx, actx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(actx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("%w after %s", ErrTimeout, c.opts.Timeout)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("%w: %s", ErrUnavailable, redact(err.Error(), c.key))
}

func (c *Client) apiError(resp *http.Response, data []byte) error {
	e := &APIError{StatusCode: resp.StatusCode, RequestID: resp.Header.Get("x-request-id"),
		RetryAfter: retryAfter(resp.Header, time.Now())}
	var body struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Param   string `json:"param"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &body) == nil {
		e.Message = redact(body.Error.Message, c.key)
		e.Type = redact(body.Error.Type, c.key)
		e.Param = redact(body.Error.Param, c.key)
		if body.Error.Code != nil {
			e.Code = redact(fmt.Sprint(body.Error.Code), c.key)
		}
	}
	if e.Message == "" {
		e.Message = http.StatusText(resp.StatusCode)
	}
	return e
}

// retryAfter reads the delay the server asked for: retry-after-ms (sent by
// OpenAI) or Retry-After in seconds or as an HTTP date.
func retryAfter(h http.Header, now time.Time) time.Duration {
	if v := h.Get("retry-after-ms"); v != "" {
		if ms, err := strconv.ParseFloat(v, 64); err == nil && ms > 0 {
			return time.Duration(ms * float64(time.Millisecond))
		}
	}
	v := h.Get("Retry-After")
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil {
		if s <= 0 {
			return 0
		}
		return time.Duration(s * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
