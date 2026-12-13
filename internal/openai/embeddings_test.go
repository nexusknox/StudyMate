package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// embedHandler answers embeddings requests with vectors derived from each
// input's position, in reverse order to check that results are re-sorted.
func embedHandler(t *testing.T, dims int, seen *[][]string) func(int, http.ResponseWriter, *http.Request) {
	return func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/embeddings" {
			http.NotFound(w, r)
			return
		}
		var body embeddingBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "", "bad json")
			return
		}
		if body.EncodingFormat != "float" || body.Dimensions != dims {
			writeError(w, http.StatusBadRequest, "", fmt.Sprintf("unexpected body %+v", body))
			return
		}
		*seen = append(*seen, body.Input)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		}
		var data []item
		for i := len(body.Input) - 1; i >= 0; i-- {
			v := make([]float64, dims)
			v[0] = float64(len(body.Input[i]))
			data = append(data, item{i, v})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list", "data": data, "model": body.Model,
			"usage": map[string]int{"prompt_tokens": 3 * len(body.Input), "total_tokens": 3 * len(body.Input)},
		})
	}
}

func TestEmbedReturnsVectorsInInputOrderAndUsage(t *testing.T) {
	var seen [][]string
	f := newFakeAPI(t, embedHandler(t, 4, &seen))
	c := newTestClient(t, f.srv.URL, &sleeps{})
	res, err := c.Embed(context.Background(), EmbeddingRequest{Model: "emb", Input: []string{"a", "bb", "ccc"}, Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Vectors) != 3 || res.Vectors[0][0] != 1 || res.Vectors[1][0] != 2 || res.Vectors[2][0] != 3 {
		t.Errorf("vectors out of order: %v", res.Vectors)
	}
	if res.Usage.PromptTokens != 9 || res.Usage.TotalTokens != 9 || res.Model != "emb" || res.Requests != 1 {
		t.Errorf("result metadata: %+v", res)
	}
}

func TestEmbedSplitsLargeRequests(t *testing.T) {
	var seen [][]string
	f := newFakeAPI(t, embedHandler(t, 2, &seen))
	c := newTestClient(t, f.srv.URL, &sleeps{}, func(o *Options) { o.MaxBatchInputs = 2 })
	input := []string{"a", "b", "c", "d", "e"}
	res, err := c.Embed(context.Background(), EmbeddingRequest{Model: "emb", Input: input, Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.Requests != 3 || len(seen) != 3 || len(res.Vectors) != 5 || res.Usage.TotalTokens != 15 {
		t.Errorf("requests=%d batches=%v vectors=%d usage=%+v", res.Requests, seen, len(res.Vectors), res.Usage)
	}
}

func TestBatches(t *testing.T) {
	in := []string{"aaaa", "bbbb", "cccc", strings.Repeat("x", 20), "d"}
	got := Batches(in, 10, 8)
	want := []Batch{{0, 2}, {2, 3}, {3, 4}, {4, 5}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("token-limited batches = %v, want %v", got, want)
	}
	got = Batches(in, 2, 1000)
	want = []Batch{{0, 2}, {2, 4}, {4, 5}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("count-limited batches = %v, want %v", got, want)
	}
	if len(Batches(nil, 10, 10)) != 0 {
		t.Error("no inputs should give no batches")
	}
	if EstimateTokens("héllo") != 5 {
		t.Error("EstimateTokens counts characters")
	}
}

func TestEmbedRejectsBadInputLocally(t *testing.T) {
	c := newTestClient(t, "http://localhost:1", &sleeps{})
	for name, req := range map[string]EmbeddingRequest{
		"no model":    {Input: []string{"a"}},
		"empty input": {Model: "m", Input: []string{"a", "  "}},
		"bad utf8":    {Model: "m", Input: []string{"\xff"}},
	} {
		if _, err := c.Embed(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: got %v, want ErrInvalidRequest", name, err)
		}
	}
}

func TestEmbedValidatesResponse(t *testing.T) {
	cases := map[string]string{
		"count":      `{"data":[{"index":0,"embedding":[1,2]}],"usage":{}}`,
		"dimensions": `{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[1,2]}],"usage":{}}`,
		"index":      `{"data":[{"index":0,"embedding":[1,2]},{"index":0,"embedding":[1,2]}],"usage":{}}`,
		"range":      `{"data":[{"index":0,"embedding":[1,2]},{"index":7,"embedding":[1,2]}],"usage":{}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
			c := newTestClient(t, f.srv.URL, &sleeps{})
			_, err := c.Embed(context.Background(), EmbeddingRequest{Model: "m", Input: []string{"a", "b"}, Dimensions: 2})
			if !errors.Is(err, ErrBadResponse) {
				t.Fatalf("got %v, want ErrBadResponse", err)
			}
		})
	}
}

func TestEmbedRetriesRateLimitThenSucceeds(t *testing.T) {
	var seen [][]string
	ok := embedHandler(t, 2, &seen)
	f := newFakeAPI(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 0 {
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "slow down")
			return
		}
		ok(n, w, r)
	})
	s := &sleeps{}
	c := newTestClient(t, f.srv.URL, s)
	res, err := c.Embed(context.Background(), EmbeddingRequest{Model: "m", Input: []string{"a"}, Dimensions: 2})
	if err != nil || len(res.Vectors) != 1 || len(s.d) != 1 {
		t.Fatalf("res=%+v err=%v sleeps=%v", res, err, s.d)
	}
}
