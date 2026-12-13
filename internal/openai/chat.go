package openai

import (
	"context"
	"fmt"
	"strings"
)

// Chat message roles.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

// ChatMessage is one message of a conversation.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatRequest is a chat completion request.
type ChatRequest struct {
	Model    string
	Messages []ChatMessage
	// MaxTokens caps the reply length (0 leaves it to the API).
	MaxTokens int
	// Temperature is sent only when not nil; some models accept only
	// their default.
	Temperature *float64
}

// ChatResult is the model's reply.
type ChatResult struct {
	Content string
	// Refusal is set instead of Content when the model declines.
	Refusal string
	// FinishReason is "stop", "length", "content_filter", ...
	FinishReason string
	Model        string
	Usage        Usage
}

type chatBody struct {
	Model               string        `json:"model"`
	Messages            []ChatMessage `json:"messages"`
	MaxCompletionTokens int           `json:"max_completion_tokens,omitempty"`
	Temperature         *float64      `json:"temperature,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content *string `json:"content"`
			Refusal *string `json:"refusal"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Model string `json:"model"`
	Usage Usage  `json:"usage"`
}

// Chat sends a conversation and returns the first reply.
func (c *Client) Chat(ctx context.Context, req ChatRequest) (*ChatResult, error) {
	if req.Model == "" {
		return nil, fmt.Errorf("%w: model is required", ErrInvalidRequest)
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("%w: at least one message is required", ErrInvalidRequest)
	}
	for i, m := range req.Messages {
		switch m.Role {
		case RoleSystem, RoleUser, RoleAssistant:
		default:
			return nil, fmt.Errorf("%w: message %d has unknown role %q", ErrInvalidRequest, i, m.Role)
		}
		if strings.TrimSpace(m.Content) == "" {
			return nil, fmt.Errorf("%w: message %d is empty", ErrInvalidRequest, i)
		}
	}
	if req.MaxTokens < 0 {
		return nil, fmt.Errorf("%w: max tokens must not be negative", ErrInvalidRequest)
	}

	var resp chatResponse
	err := c.post(ctx, "/chat/completions", chatBody{Model: req.Model, Messages: req.Messages,
		MaxCompletionTokens: req.MaxTokens, Temperature: req.Temperature}, &resp)
	if err != nil {
		return nil, err
	}
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("%w: no choices in chat response", ErrBadResponse)
	}
	ch := resp.Choices[0]
	res := &ChatResult{FinishReason: ch.FinishReason, Model: resp.Model, Usage: resp.Usage}
	if ch.Message.Content != nil {
		res.Content = *ch.Message.Content
	}
	if ch.Message.Refusal != nil {
		res.Refusal = *ch.Message.Refusal
	}
	if res.Content == "" && res.Refusal == "" && res.FinishReason != "length" && res.FinishReason != "content_filter" {
		return nil, fmt.Errorf("%w: empty chat reply (finish reason %q)", ErrBadResponse, res.FinishReason)
	}
	return res, nil
}
