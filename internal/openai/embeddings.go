package openai

import (
	"context"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// EmbeddingRequest asks for one vector per input.
type EmbeddingRequest struct {
	Model string
	Input []string
	// Dimensions shortens the vectors (text-embedding-3 models). 0 keeps
	// the model's native size. When set, every returned vector is checked
	// against it.
	Dimensions int
}

// EmbeddingResult holds the vectors in input order.
type EmbeddingResult struct {
	Vectors [][]float32
	// Model is the model name the API reports.
	Model string
	Usage Usage
	// Requests is the number of API requests made (inputs are split into
	// batches by count and size).
	Requests int
}

type embeddingBody struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	Dimensions     int      `json:"dimensions,omitempty"`
	EncodingFormat string   `json:"encoding_format"`
}

type embeddingResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
	Model string `json:"model"`
	Usage Usage  `json:"usage"`
}

// Embed returns embeddings for req.Input. Large inputs are sent in several
// requests (see Batches); the result is the same as for one request.
func (c *Client) Embed(ctx context.Context, req EmbeddingRequest) (*EmbeddingResult, error) {
	if req.Model == "" {
		return nil, fmt.Errorf("%w: model is required", ErrInvalidRequest)
	}
	if req.Dimensions < 0 {
		return nil, fmt.Errorf("%w: dimensions must not be negative", ErrInvalidRequest)
	}
	for i, s := range req.Input {
		if strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("%w: input %d is empty", ErrInvalidRequest, i)
		}
		if !utf8.ValidString(s) {
			return nil, fmt.Errorf("%w: input %d is not valid UTF-8", ErrInvalidRequest, i)
		}
	}
	res := &EmbeddingResult{Vectors: make([][]float32, 0, len(req.Input))}
	for _, b := range Batches(req.Input, c.opts.MaxBatchInputs, c.opts.MaxBatchTokens) {
		vecs, model, usage, err := c.embedBatch(ctx, req, req.Input[b.Start:b.End])
		if err != nil {
			return nil, err
		}
		res.Vectors = append(res.Vectors, vecs...)
		res.Model = model
		res.Usage = res.Usage.Add(usage)
		res.Requests++
	}
	return res, nil
}

func (c *Client) embedBatch(ctx context.Context, req EmbeddingRequest, input []string) ([][]float32, string, Usage, error) {
	var resp embeddingResponse
	err := c.post(ctx, "/embeddings", embeddingBody{Model: req.Model, Input: input,
		Dimensions: req.Dimensions, EncodingFormat: "float"}, &resp)
	if err != nil {
		return nil, "", Usage{}, err
	}
	if len(resp.Data) != len(input) {
		return nil, "", Usage{}, fmt.Errorf("%w: got %d embeddings for %d inputs", ErrBadResponse, len(resp.Data), len(input))
	}
	vecs := make([][]float32, len(input))
	for _, d := range resp.Data {
		if d.Index < 0 || d.Index >= len(input) || vecs[d.Index] != nil {
			return nil, "", Usage{}, fmt.Errorf("%w: invalid or repeated embedding index %d", ErrBadResponse, d.Index)
		}
		if len(d.Embedding) == 0 || (req.Dimensions > 0 && len(d.Embedding) != req.Dimensions) {
			return nil, "", Usage{}, fmt.Errorf("%w: embedding has %d dimensions, want %d",
				ErrBadResponse, len(d.Embedding), req.Dimensions)
		}
		v := make([]float32, len(d.Embedding))
		for i, f := range d.Embedding {
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return nil, "", Usage{}, fmt.Errorf("%w: embedding contains a non-finite value", ErrBadResponse)
			}
			v[i] = float32(f)
		}
		vecs[d.Index] = v
	}
	return vecs, resp.Model, resp.Usage, nil
}

// Batch is a half-open range of inputs sent in one request.
type Batch struct{ Start, End int }

// EstimateTokens returns a conservative token estimate for s: one token per
// character. Real English text averages about four characters per token,
// so batches sized with it stay well inside the API's per-request limit.
func EstimateTokens(s string) int {
	return utf8.RuneCountInString(s)
}

// Batches splits inputs into consecutive ranges of at most maxInputs inputs
// and maxTokens estimated tokens. An input larger than maxTokens gets a
// batch of its own (the API then decides whether it fits the model).
func Batches(inputs []string, maxInputs, maxTokens int) []Batch {
	maxInputs = max(maxInputs, 1)
	var out []Batch
	start, tokens := 0, 0
	for i, s := range inputs {
		t := EstimateTokens(s)
		if i > start && (i-start >= maxInputs || tokens+t > maxTokens) {
			out = append(out, Batch{start, i})
			start, tokens = i, 0
		}
		tokens += t
	}
	if start < len(inputs) {
		out = append(out, Batch{start, len(inputs)})
	}
	return out
}
