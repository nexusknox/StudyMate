package service_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/openai"
	"github.com/nexusknox/studymate/internal/service"
	"github.com/nexusknox/studymate/internal/testutil"
)

type fakeChat struct {
	req openai.ChatRequest
	res *openai.ChatResult
	err error
}

func (f *fakeChat) Chat(_ context.Context, req openai.ChatRequest) (*openai.ChatResult, error) {
	f.req = req
	return f.res, f.err
}

func TestChatCompleteRecordsUsage(t *testing.T) {
	store := testutil.NewMemoryStore()
	clock := testutil.NewClock(time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC))
	client := &fakeChat{res: &openai.ChatResult{Content: "ATP.", FinishReason: "stop", Model: "chat-1-2026",
		Usage: openai.Usage{PromptTokens: 20, CompletionTokens: 2, TotalTokens: 22}}}
	svc := service.NewChatService(client, store.Usage(), "chat-1", 256, testutil.DiscardLogger(), service.WithClock(clock.Now))
	if !svc.Enabled() {
		t.Fatal("service should be enabled")
	}
	msgs := []openai.ChatMessage{{Role: openai.RoleUser, Content: "What do mitochondria make?"}}
	res, err := svc.Complete(context.Background(), 7, msgs)
	if err != nil || res.Content != "ATP." {
		t.Fatalf("Complete = %+v, %v", res, err)
	}
	if client.req.Model != "chat-1" || client.req.MaxTokens != 256 || len(client.req.Messages) != 1 {
		t.Errorf("request: %+v", client.req)
	}
	want := models.AIUsage{UserID: 7, Operation: models.OperationChat, Model: "chat-1-2026", Requests: 1,
		PromptTokens: 20, CompletionTokens: 2, TotalTokens: 22, CreatedAt: clock.Now()}
	if got := store.Usage().Entries(); len(got) != 1 || got[0] != want {
		t.Errorf("usage = %+v", got)
	}
}

func TestChatErrorsAreReturnedWithoutUsage(t *testing.T) {
	store := testutil.NewMemoryStore()
	client := &fakeChat{err: fmt.Errorf("wrapped: %w", openai.ErrRateLimited)}
	svc := service.NewChatService(client, store.Usage(), "chat-1", 0, testutil.DiscardLogger())
	_, err := svc.Complete(context.Background(), 1, []openai.ChatMessage{{Role: openai.RoleUser, Content: "hi"}})
	if !errors.Is(err, openai.ErrRateLimited) || len(store.Usage().Entries()) != 0 {
		t.Fatalf("err=%v usage=%v", err, store.Usage().Entries())
	}
	if msg := service.AIErrorMessage(err); msg != "The AI service is busy. Please wait a moment and try again." {
		t.Errorf("message = %q", msg)
	}
}

func TestChatDisabledWithoutClient(t *testing.T) {
	svc := service.NewChatService(nil, testutil.NewMemoryStore().Usage(), "chat-1", 0, testutil.DiscardLogger())
	if svc.Enabled() {
		t.Fatal("service without a client should be disabled")
	}
	_, err := svc.Complete(context.Background(), 1, []openai.ChatMessage{{Role: openai.RoleUser, Content: "hi"}})
	if !errors.Is(err, service.ErrAIDisabled) {
		t.Fatalf("got %v", err)
	}
}

func TestAIErrorMessageHidesDetails(t *testing.T) {
	cases := []error{
		service.ErrAIDisabled,
		&openai.APIError{StatusCode: 401, Message: "Incorrect API key provided: sk-...abcd"},
		&openai.APIError{StatusCode: 429, Code: "insufficient_quota"},
		&openai.APIError{StatusCode: 400, Message: "maximum context length is 128000 tokens"},
		fmt.Errorf("%w after 1m", openai.ErrTimeout),
		errors.New("dial tcp 10.0.0.1:443: connection refused"),
		context.Canceled,
	}
	seen := map[string]bool{}
	for _, err := range cases {
		msg := service.AIErrorMessage(err)
		if msg == "" || msg == err.Error() {
			t.Errorf("%v: message %q", err, msg)
		}
		seen[msg] = true
	}
	if len(seen) < 5 {
		t.Errorf("expected distinct messages per error kind, got %d", len(seen))
	}
}
