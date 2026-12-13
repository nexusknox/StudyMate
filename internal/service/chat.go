package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/openai"
)

// ErrAIDisabled is returned by AI features when no API key is configured.
var ErrAIDisabled = errors.New("AI features are not configured")

// ChatCompleter sends chat completion requests; *openai.Client in
// production.
type ChatCompleter interface {
	Chat(ctx context.Context, req openai.ChatRequest) (*openai.ChatResult, error)
}

// ChatService runs chat completions for a user and records their token
// usage. It is the building block for question answering (a later phase);
// prompts and retrieval are added there.
type ChatService struct {
	client    ChatCompleter
	usage     UsageRecorder
	model     string
	maxTokens int
	logger    *slog.Logger
	now       func() time.Time
}

// NewChatService returns a chat service. A nil client gives a disabled
// service whose calls return ErrAIDisabled.
func NewChatService(client ChatCompleter, usage UsageRecorder, model string, maxTokens int,
	logger *slog.Logger, options ...Option) *ChatService {
	o := applyOptions(options)
	return &ChatService{client: client, usage: usage, model: model, maxTokens: maxTokens, logger: logger, now: o.now}
}

// Enabled reports whether chat completions can be made.
func (s *ChatService) Enabled() bool { return s.client != nil && s.model != "" }

// Complete sends the conversation on behalf of userID and returns the
// model's reply. Token usage is recorded even when the reply is cut off.
func (s *ChatService) Complete(ctx context.Context, userID int64, messages []openai.ChatMessage) (*openai.ChatResult, error) {
	if !s.Enabled() {
		return nil, ErrAIDisabled
	}
	start := time.Now()
	res, err := s.client.Chat(ctx, openai.ChatRequest{Model: s.model, Messages: messages, MaxTokens: s.maxTokens})
	if err != nil {
		s.logger.WarnContext(ctx, "chat completion failed", "user_id", userID, "err", err)
		return nil, err
	}
	model := res.Model
	if model == "" {
		model = s.model
	}
	if err := s.usage.Record(context.WithoutCancel(ctx), models.AIUsage{
		UserID: userID, Operation: models.OperationChat, Model: model, Requests: 1,
		PromptTokens: res.Usage.PromptTokens, CompletionTokens: res.Usage.CompletionTokens,
		TotalTokens: res.Usage.TotalTokens, CreatedAt: s.now(),
	}); err != nil {
		s.logger.WarnContext(ctx, "could not record AI usage", "user_id", userID, "err", err)
	}
	s.logger.InfoContext(ctx, "chat completion", "user_id", userID, "model", model,
		"tokens", res.Usage.TotalTokens, "finish_reason", res.FinishReason, "duration_ms", time.Since(start).Milliseconds())
	return res, nil
}

// AIErrorMessage turns an AI error into a message for the user, without
// internal details.
func AIErrorMessage(err error) string {
	switch {
	case errors.Is(err, ErrAIDisabled), errors.Is(err, openai.ErrNotConfigured):
		return "AI features are not set up on this server."
	case errors.Is(err, openai.ErrAuth), errors.Is(err, openai.ErrQuota):
		return "The AI service is not available right now because of a configuration problem. Please try again later."
	case errors.Is(err, openai.ErrRateLimited):
		return "The AI service is busy. Please wait a moment and try again."
	case errors.Is(err, openai.ErrTimeout):
		return "The AI service took too long to answer. Please try again."
	case errors.Is(err, openai.ErrInvalidRequest):
		return "The AI service could not handle this request."
	case errors.Is(err, context.Canceled):
		return "The request was cancelled."
	}
	return "The AI service is unavailable right now. Please try again later."
}
