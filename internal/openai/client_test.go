package openai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "test-secret-key-123"

// fakeAPI is an httptest server whose responses are scripted per call.
type fakeAPI struct {
	srv   *httptest.Server
	calls atomic.Int32
	// respond handles call n (0-based).
	respond func(n int, w http.ResponseWriter, r *http.Request)
}

func newFakeAPI(t *testing.T, respond func(n int, w http.ResponseWriter, r *http.Request)) *fakeAPI {
	t.Helper()
	f := &fakeAPI{respond: respond}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(f.calls.Add(1)) - 1
		if got := r.Header.Get("Authorization"); got != "Bearer "+testKey {
			http.Error(w, "missing auth", http.StatusTeapot)
			return
		}
		f.respond(n, w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// sleeps records the delays the client waited for, without waiting.
type sleeps struct {
	mu sync.Mutex
	d  []time.Duration
}

func (s *sleeps) sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	s.d = append(s.d, d)
	s.mu.Unlock()
	return ctx.Err()
}

func newTestClient(t *testing.T, base string, s *sleeps, mod ...func(*Options)) *Client {
	t.Helper()
	o := Options{APIKey: testKey, BaseURL: base, Timeout: 2 * time.Second, MaxRetries: 3,
		InitialBackoff: 100 * time.Millisecond, MaxBackoff: time.Second, Sleep: s.sleep,
		Jitter: func() float64 { return 0.5 }}
	for _, m := range mod {
		m(&o)
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":{"message":%q,"type":"error_type","param":null,"code":%q}}`, msg, code)
}

func okHandler(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"ok":true}`)
}

type okResp struct {
	OK bool `json:"ok"`
}

func TestNewRequiresKey(t *testing.T) {
	if _, err := New(Options{}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v, want ErrNotConfigured", err)
	}
	if _, err := New(Options{APIKey: "k", BaseURL: "ftp://x"}); err == nil {
		t.Fatal("expected invalid base URL error")
	}
}

func TestPostSendsJSONWithAuth(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/thing" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad request shape", http.StatusBadRequest)
			return
		}
		okHandler(w)
	})
	c := newTestClient(t, f.srv.URL+"/v1/", &sleeps{})
	var out okResp
	if err := c.post(context.Background(), "/thing", map[string]string{"a": "b"}, &out); err != nil || !out.OK {
		t.Fatalf("post: %v %+v", err, out)
	}
}

func TestRetriesServerErrorsWithExponentialBackoff(t *testing.T) {
	f := newFakeAPI(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n < 3 {
			writeError(w, http.StatusInternalServerError, "server_error", "boom")
			return
		}
		okHandler(w)
	})
	s := &sleeps{}
	c := newTestClient(t, f.srv.URL, s)
	var out okResp
	if err := c.post(context.Background(), "/x", struct{}{}, &out); err != nil {
		t.Fatal(err)
	}
	if f.calls.Load() != 4 {
		t.Errorf("calls = %d, want 4", f.calls.Load())
	}
	// Jitter 0.5: delay = d/2 + d/4 for d = 100ms, 200ms, 400ms.
	want := []time.Duration{75 * time.Millisecond, 150 * time.Millisecond, 300 * time.Millisecond}
	if fmt.Sprint(s.d) != fmt.Sprint(want) {
		t.Errorf("delays = %v, want %v", s.d, want)
	}
}

func TestBackoffIsCappedAndJittered(t *testing.T) {
	c := newTestClient(t, "http://localhost", &sleeps{}, func(o *Options) {
		o.Jitter = func() float64 { return 0.999 }
	})
	if d := c.backoff(30); d > time.Second || d < 900*time.Millisecond {
		t.Errorf("backoff(30) = %v, want just under MaxBackoff", d)
	}
	c.jitter = func() float64 { return 0 }
	if d := c.backoff(0); d != 50*time.Millisecond {
		t.Errorf("backoff(0) with no jitter = %v, want 50ms", d)
	}
}

func TestGivesUpAfterMaxRetries(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-request-id", "req_123")
		writeError(w, http.StatusServiceUnavailable, "", "overloaded")
	})
	c := newTestClient(t, f.srv.URL, &sleeps{})
	err := c.post(context.Background(), "/x", struct{}{}, &okResp{})
	if !errors.Is(err, ErrServer) || !Retryable(err) {
		t.Fatalf("got %v, want ErrServer", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.RequestID != "req_123" || apiErr.StatusCode != 503 {
		t.Errorf("api error details: %+v", apiErr)
	}
	if f.calls.Load() != 4 {
		t.Errorf("calls = %d, want 1 + 3 retries", f.calls.Load())
	}
}

func TestNoRetries(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusBadGateway, "", "bad gateway")
	})
	c := newTestClient(t, f.srv.URL, &sleeps{}, func(o *Options) { o.MaxRetries = NoRetries })
	if err := c.post(context.Background(), "/x", struct{}{}, &okResp{}); !errors.Is(err, ErrServer) {
		t.Fatal(err)
	}
	if f.calls.Load() != 1 {
		t.Errorf("calls = %d, want 1", f.calls.Load())
	}
}

func TestHonorsRetryAfter(t *testing.T) {
	cases := map[string]struct {
		header, value string
		want          time.Duration
	}{
		"seconds":      {"Retry-After", "2", 2 * time.Second},
		"milliseconds": {"retry-after-ms", "1500", 1500 * time.Millisecond},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t, func(n int, w http.ResponseWriter, _ *http.Request) {
				if n == 0 {
					w.Header().Set(tc.header, tc.value)
					writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "slow down")
					return
				}
				okHandler(w)
			})
			s := &sleeps{}
			c := newTestClient(t, f.srv.URL, s)
			if err := c.post(context.Background(), "/x", struct{}{}, &okResp{}); err != nil {
				t.Fatal(err)
			}
			if len(s.d) != 1 || s.d[0] != tc.want {
				t.Errorf("delays = %v, want [%v]", s.d, tc.want)
			}
		})
	}
}

func TestRetryAfterHTTPDate(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	h := http.Header{}
	h.Set("Retry-After", now.Add(10*time.Second).Format(http.TimeFormat))
	if d := retryAfter(h, now); d != 10*time.Second {
		t.Errorf("retryAfter = %v, want 10s", d)
	}
	h.Set("Retry-After", "garbage")
	if d := retryAfter(h, now); d != 0 {
		t.Errorf("garbage Retry-After = %v, want 0", d)
	}
}

func TestRetryAfterTooLongStopsRetrying(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "come back later")
	})
	s := &sleeps{}
	c := newTestClient(t, f.srv.URL, s)
	err := c.post(context.Background(), "/x", struct{}{}, &okResp{})
	var apiErr *APIError
	if !errors.Is(err, ErrRateLimited) || !errors.As(err, &apiErr) || apiErr.RetryAfter != time.Hour {
		t.Fatalf("got %v", err)
	}
	if f.calls.Load() != 1 || len(s.d) != 0 {
		t.Errorf("calls=%d sleeps=%v; a long Retry-After must not be waited for", f.calls.Load(), s.d)
	}
}

func TestDoesNotRetryClientErrors(t *testing.T) {
	cases := []struct {
		status int
		code   string
		kind   error
	}{
		{http.StatusUnauthorized, "invalid_api_key", ErrAuth},
		{http.StatusForbidden, "", ErrAuth},
		{http.StatusBadRequest, "invalid_request_error", ErrInvalidRequest},
		{http.StatusNotFound, "model_not_found", ErrInvalidRequest},
		{http.StatusTooManyRequests, "insufficient_quota", ErrQuota},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status, tc.code), func(t *testing.T) {
			f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
				writeError(w, tc.status, tc.code, "nope")
			})
			c := newTestClient(t, f.srv.URL, &sleeps{})
			err := c.post(context.Background(), "/x", struct{}{}, &okResp{})
			if !errors.Is(err, tc.kind) || Retryable(err) {
				t.Fatalf("got %v, want non-retryable %v", err, tc.kind)
			}
			if f.calls.Load() != 1 {
				t.Errorf("calls = %d, want 1", f.calls.Load())
			}
		})
	}
}

func TestErrorsNeverContainTheKey(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusUnauthorized, "invalid_api_key", "Incorrect API key provided: "+testKey+".")
	})
	c := newTestClient(t, f.srv.URL, &sleeps{})
	err := c.post(context.Background(), "/x", struct{}{}, &okResp{})
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("error leaks the key: %v", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") || !strings.Contains(err.Error(), "invalid_api_key") {
		t.Errorf("error lost its explanation: %v", err)
	}
}

func TestLongErrorMessagesAreBounded(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusBadRequest, "", strings.Repeat("x", 5000))
	})
	c := newTestClient(t, f.srv.URL, &sleeps{})
	err := c.post(context.Background(), "/x", struct{}{}, &okResp{})
	if err == nil || len(err.Error()) > 700 {
		t.Fatalf("error not bounded: %d bytes", len(err.Error()))
	}
}

func TestNonJSONErrorBody(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, "<html>proxy error</html>")
	})
	c := newTestClient(t, f.srv.URL, &sleeps{}, func(o *Options) { o.MaxRetries = NoRetries })
	err := c.post(context.Background(), "/x", struct{}{}, &okResp{})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Message != "Bad Gateway" || !errors.Is(err, ErrServer) {
		t.Fatalf("got %v", err)
	}
}

func TestMalformedSuccessBody(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{not json")
	})
	c := newTestClient(t, f.srv.URL, &sleeps{})
	if err := c.post(context.Background(), "/x", struct{}{}, &okResp{}); !errors.Is(err, ErrBadResponse) || Retryable(err) {
		t.Fatalf("got %v, want ErrBadResponse", err)
	}
}

func TestAttemptTimeoutIsRetried(t *testing.T) {
	release := make(chan struct{})
	f := newFakeAPI(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 0 {
			select {
			case <-release:
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		okHandler(w)
	})
	// Registered after the server so it runs before the server closes.
	t.Cleanup(func() { close(release) })
	c := newTestClient(t, f.srv.URL, &sleeps{}, func(o *Options) { o.Timeout = 100 * time.Millisecond })
	if err := c.post(context.Background(), "/x", struct{}{}, &okResp{}); err != nil {
		t.Fatalf("second attempt should succeed: %v", err)
	}
	if f.calls.Load() != 2 {
		t.Errorf("calls = %d, want 2", f.calls.Load())
	}
}

func TestTimeoutAfterRetries(t *testing.T) {
	f := newFakeAPI(t, func(_ int, _ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(500 * time.Millisecond):
		}
	})
	c := newTestClient(t, f.srv.URL, &sleeps{}, func(o *Options) {
		o.Timeout = 50 * time.Millisecond
		o.MaxRetries = 1
	})
	if err := c.post(context.Background(), "/x", struct{}{}, &okResp{}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("got %v, want ErrTimeout", err)
	}
}

func TestUnreachableServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	c := newTestClient(t, base, &sleeps{}, func(o *Options) { o.MaxRetries = 1 })
	err := c.post(context.Background(), "/x", struct{}{}, &okResp{})
	if !errors.Is(err, ErrUnavailable) || !Retryable(err) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
}

func TestCancelledContextStopsRetries(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusInternalServerError, "", "boom")
	})
	ctx, cancel := context.WithCancel(context.Background())
	c := newTestClient(t, f.srv.URL, &sleeps{}, func(o *Options) {
		o.Sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	})
	if err := c.post(ctx, "/x", struct{}{}, &okResp{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if f.calls.Load() != 1 {
		t.Errorf("calls = %d, want 1", f.calls.Load())
	}
}

func TestWorstCaseDuration(t *testing.T) {
	c := newTestClient(t, "http://localhost", &sleeps{}, func(o *Options) {
		o.Timeout, o.MaxRetries, o.MaxBackoff, o.MaxRetryAfter = 10*time.Second, 2, 5*time.Second, 20*time.Second
	})
	if got := c.WorstCaseDuration(); got != 3*10*time.Second+2*20*time.Second {
		t.Errorf("WorstCaseDuration = %v", got)
	}
}
