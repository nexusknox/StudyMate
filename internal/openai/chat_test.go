package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestChatSendsMessagesAndParsesReply(t *testing.T) {
	var got map[string]any
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		fmt.Fprint(w, `{"id":"c1","model":"chat-1","choices":[{"index":0,"message":{"role":"assistant","content":"Mitochondria.","refusal":null},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15}}`)
	})
	c := newTestClient(t, f.srv.URL, &sleeps{})
	temp := 0.2
	res, err := c.Chat(context.Background(), ChatRequest{Model: "chat-1", MaxTokens: 50, Temperature: &temp,
		Messages: []ChatMessage{{RoleSystem, "Answer briefly."}, {RoleUser, "Powerhouse of the cell?"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Content != "Mitochondria." || res.FinishReason != "stop" || res.Model != "chat-1" ||
		res.Usage != (Usage{PromptTokens: 12, CompletionTokens: 3, TotalTokens: 15}) {
		t.Errorf("result: %+v", res)
	}
	msgs, _ := got["messages"].([]any)
	if got["model"] != "chat-1" || len(msgs) != 2 || got["max_completion_tokens"] != float64(50) || got["temperature"] != 0.2 {
		t.Errorf("request body: %v", got)
	}
}

func TestChatOmitsUnsetOptions(t *testing.T) {
	var got map[string]any
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{}}`)
	})
	c := newTestClient(t, f.srv.URL, &sleeps{})
	if _, err := c.Chat(context.Background(), ChatRequest{Model: "m", Messages: []ChatMessage{{RoleUser, "hi"}}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["temperature"]; ok {
		t.Error("temperature sent although unset")
	}
	if _, ok := got["max_completion_tokens"]; ok {
		t.Error("max_completion_tokens sent although unset")
	}
}

func TestChatRefusal(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":null,"refusal":"I can't help with that."},"finish_reason":"stop"}],"usage":{}}`)
	})
	c := newTestClient(t, f.srv.URL, &sleeps{})
	res, err := c.Chat(context.Background(), ChatRequest{Model: "m", Messages: []ChatMessage{{RoleUser, "x"}}})
	if err != nil || res.Refusal == "" || res.Content != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestChatRejectsBadResponsesAndRequests(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"choices":[],"usage":{}}`)
	})
	c := newTestClient(t, f.srv.URL, &sleeps{})
	if _, err := c.Chat(context.Background(), ChatRequest{Model: "m", Messages: []ChatMessage{{RoleUser, "x"}}}); !errors.Is(err, ErrBadResponse) {
		t.Errorf("no choices: got %v", err)
	}
	for name, req := range map[string]ChatRequest{
		"no model":    {Messages: []ChatMessage{{RoleUser, "x"}}},
		"no messages": {Model: "m"},
		"bad role":    {Model: "m", Messages: []ChatMessage{{"tool", "x"}}},
		"empty":       {Model: "m", Messages: []ChatMessage{{RoleUser, " "}}},
	} {
		if _, err := c.Chat(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: got %v, want ErrInvalidRequest", name, err)
		}
	}
}

func TestChatMapsAPIErrors(t *testing.T) {
	f := newFakeAPI(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusBadRequest, "context_length_exceeded", "too long")
	})
	c := newTestClient(t, f.srv.URL, &sleeps{})
	_, err := c.Chat(context.Background(), ChatRequest{Model: "m", Messages: []ChatMessage{{RoleUser, "x"}}})
	var apiErr *APIError
	if !errors.Is(err, ErrInvalidRequest) || !errors.As(err, &apiErr) || apiErr.Code != "context_length_exceeded" {
		t.Fatalf("got %v", err)
	}
}
