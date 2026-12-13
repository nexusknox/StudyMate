package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/openai"
)

// EmbeddingQueue is the persistence the embedding workers need. See
// repository.EmbeddingRepository for the state machine it implements.
type EmbeddingQueue interface {
	ClaimNext(ctx context.Context, now time.Time) (*models.Document, error)
	PendingChunks(ctx context.Context, documentID int64, limit int) ([]models.ChunkText, error)
	ClearEmbeddings(ctx context.Context, d *models.Document) error
	SaveEmbeddings(ctx context.Context, d *models.Document, model string, vectors []models.ChunkEmbedding, now time.Time) error
	Complete(ctx context.Context, d *models.Document, model string, dims int, at time.Time) error
	Fail(ctx context.Context, d *models.Document, message string) error
	Requeue(ctx context.Context, d *models.Document, message string, countAttempt bool) error
	RecoverStale(ctx context.Context, startedBefore time.Time, maxAttempts int, failMessage string) (int64, error)
	QueueOutdated(ctx context.Context, model string, dims int) (int64, error)
}

// UsageRecorder appends to the AI token usage log.
type UsageRecorder interface {
	Record(ctx context.Context, u models.AIUsage) error
}

// Embedder computes embeddings; *openai.Client in production.
type Embedder interface {
	Embed(ctx context.Context, req openai.EmbeddingRequest) (*openai.EmbeddingResult, error)
}

// EmbeddingOptions configure the embedding service.
type EmbeddingOptions struct {
	Model      string
	Dimensions int
	// BatchSize is the number of chunks embedded per API call and stored
	// per transaction.
	BatchSize int
	// MaxAttempts is how many worker runs a document gets after temporary
	// errors before its embeddings are marked failed.
	MaxAttempts int
	// StaleAfter is how long a run may go without storing a batch before
	// it is considered abandoned by a stopped server. It must exceed the
	// longest single API call including retries.
	StaleAfter time.Duration
}

// Messages stored on documents. They are shown to the document's owner,
// so they never contain internal error details.
const (
	msgEmbedTemporary = "The AI service is busy or unreachable. Search indexing will be retried automatically."
	msgEmbedPaused    = "Search indexing is paused because the AI service is not available with the current " +
		"configuration. It resumes automatically once an administrator fixes it."
	msgEmbedRejected    = "The AI service could not index this document's text."
	msgEmbedInterrupted = "Search indexing was interrupted repeatedly. Use Retry to try again."
)

// EmbeddingService computes and stores vector embeddings for document
// chunks. It is driven by background workers (see package jobs).
//
// State machine (documents.embedding_status):
//
//	none --text processed--> pending --claim--> processing --all chunks embedded--> ready
//	    processing --rejected input--> failed --user retry--> pending
//	    processing --temporary error--> pending (until MaxAttempts, then failed)
//	    processing --configuration error (key, quota, model)--> pending, attempt not counted
//	    processing --server stopped--> pending (recovered by the stale task)
//
// Chunks are embedded in batches and every batch is stored at once, so a
// run that stops part-way resumes where it left off.
type EmbeddingService struct {
	queue    EmbeddingQueue
	embedder Embedder
	usage    UsageRecorder
	opts     EmbeddingOptions
	logger   *slog.Logger
	now      func() time.Time
}

// NewEmbeddingService validates the options and returns the service.
func NewEmbeddingService(queue EmbeddingQueue, embedder Embedder, usage UsageRecorder, opts EmbeddingOptions,
	logger *slog.Logger, options ...Option) (*EmbeddingService, error) {
	switch {
	case opts.Model == "":
		return nil, errors.New("embedding: model is required")
	case opts.Dimensions < 1:
		return nil, errors.New("embedding: dimensions must be positive")
	case opts.BatchSize < 1 || opts.MaxAttempts < 1 || opts.StaleAfter <= 0:
		return nil, errors.New("embedding: batch size, max attempts and stale timeout must be positive")
	}
	o := applyOptions(options)
	return &EmbeddingService{queue: queue, embedder: embedder, usage: usage, opts: opts, logger: logger, now: o.now}, nil
}

// QueueOutdated queues documents embedded with another model or size for
// re-embedding. It is run at startup.
func (s *EmbeddingService) QueueOutdated(ctx context.Context) (int64, error) {
	n, err := s.queue.QueueOutdated(ctx, s.opts.Model, s.opts.Dimensions)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		s.logger.InfoContext(ctx, "embedding model changed; documents queued for re-embedding",
			"count", n, "model", s.opts.Model, "dimensions", s.opts.Dimensions)
	}
	return n, nil
}

// RecoverStale requeues (or fails, when out of attempts) documents whose
// embedding run was abandoned by a stopped server.
func (s *EmbeddingService) RecoverStale(ctx context.Context) (int64, error) {
	n, err := s.queue.RecoverStale(ctx, s.now().Add(-s.opts.StaleAfter), s.opts.MaxAttempts, msgEmbedInterrupted)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		s.logger.InfoContext(ctx, "recovered interrupted embedding runs", "count", n)
	}
	return n, nil
}

// ProcessNext claims the next document waiting for embeddings and embeds
// all of its chunks. It returns an error only when the queue itself cannot
// be used.
func (s *EmbeddingService) ProcessNext(ctx context.Context) (Outcome, error) {
	d, err := s.queue.ClaimNext(ctx, s.now())
	if errors.Is(err, models.ErrNotFound) {
		return OutcomeIdle, nil
	}
	if err != nil {
		return OutcomeIdle, fmt.Errorf("claim document for embedding: %w", err)
	}
	log := s.logger.With("document_id", d.ID, "user_id", d.UserID, "attempt", d.EmbeddingAttempts)
	start := time.Now()

	embedded, tokens, runErr := s.run(ctx, d)

	// Record the outcome even if ctx was cancelled (shutdown).
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	if runErr == nil {
		err := s.queue.Complete(saveCtx, d, s.opts.Model, s.opts.Dimensions, s.now())
		if errors.Is(err, models.ErrNotFound) {
			log.InfoContext(ctx, "document changed during embedding; run discarded")
			return OutcomeDone, nil
		}
		if err == nil {
			log.InfoContext(ctx, "document embedded", "chunks", embedded, "tokens", tokens,
				"model", s.opts.Model, "duration_ms", time.Since(start).Milliseconds())
			return OutcomeDone, nil
		}
		runErr = err
	}
	if errors.Is(runErr, errRunDiscarded) {
		log.InfoContext(ctx, "document changed during embedding; run discarded")
		return OutcomeDone, nil
	}

	switch {
	case ctx.Err() != nil:
		log.InfoContext(ctx, "embedding interrupted by shutdown; requeued", "chunks_done", embedded)
		return OutcomeRetry, s.record(saveCtx, d, s.queue.Requeue(saveCtx, d, "", false))
	case configurationError(runErr):
		// Not the document's fault: keep its attempts and pause.
		log.ErrorContext(ctx, "embedding paused: AI service configuration problem", "err", runErr)
		return OutcomeRetry, s.record(saveCtx, d, s.queue.Requeue(saveCtx, d, msgEmbedPaused, false))
	case errors.Is(runErr, openai.ErrInvalidRequest):
		log.WarnContext(ctx, "embedding rejected by the AI service", "err", runErr)
		return OutcomeDone, s.record(saveCtx, d, s.queue.Fail(saveCtx, d, msgEmbedRejected))
	case d.EmbeddingAttempts < s.opts.MaxAttempts:
		log.WarnContext(ctx, "temporary embedding error; will retry", "err", runErr, "chunks_done", embedded)
		return OutcomeRetry, s.record(saveCtx, d, s.queue.Requeue(saveCtx, d, msgEmbedTemporary, true))
	default:
		log.ErrorContext(ctx, "embedding failed after retries", "err", runErr)
		msg := fmt.Sprintf("Search indexing failed %d times because of a temporary problem. Use Retry to try again later.",
			d.EmbeddingAttempts)
		return OutcomeDone, s.record(saveCtx, d, s.queue.Fail(saveCtx, d, msg))
	}
}

// errRunDiscarded means the document was deleted, re-processed or retried
// while the run was going on.
var errRunDiscarded = errors.New("embedding run no longer current")

// run embeds the document's chunks that have no embedding yet. It returns
// how many chunks were embedded and the tokens used.
func (s *EmbeddingService) run(ctx context.Context, d *models.Document) (int, int, error) {
	if d.EmbeddingModel != "" && (d.EmbeddingModel != s.opts.Model || d.EmbeddingDimensions != s.opts.Dimensions) {
		// Vectors from another model cannot be mixed with new ones.
		if err := s.queue.ClearEmbeddings(ctx, d); err != nil {
			return 0, 0, runError(err)
		}
	}
	embedded, tokens := 0, 0
	// Each pass stores at least one chunk; the bound guards against a
	// store that never reports progress.
	maxPasses := d.ChunkCount/s.opts.BatchSize + 2
	for pass := 0; pass < maxPasses; pass++ {
		chunks, err := s.queue.PendingChunks(ctx, d.ID, s.opts.BatchSize)
		if err != nil {
			return embedded, tokens, fmt.Errorf("load chunks: %w", err)
		}
		if len(chunks) == 0 {
			return embedded, tokens, nil
		}
		input := make([]string, len(chunks))
		for i, c := range chunks {
			input[i] = c.Content
		}
		res, err := s.embedder.Embed(ctx, openai.EmbeddingRequest{Model: s.opts.Model, Input: input, Dimensions: s.opts.Dimensions})
		if err != nil {
			return embedded, tokens, err
		}
		// Tokens were spent even if storing fails below.
		s.recordUsage(ctx, d, res)
		tokens += res.Usage.TotalTokens
		if len(res.Vectors) != len(chunks) {
			return embedded, tokens, fmt.Errorf("%w: %d vectors for %d chunks", openai.ErrBadResponse, len(res.Vectors), len(chunks))
		}
		vectors := make([]models.ChunkEmbedding, len(chunks))
		for i, c := range chunks {
			vectors[i] = models.ChunkEmbedding{ChunkID: c.ID, Vector: res.Vectors[i]}
		}
		if err := s.queue.SaveEmbeddings(ctx, d, s.opts.Model, vectors, s.now()); err != nil {
			return embedded, tokens, runError(err)
		}
		embedded += len(chunks)
	}
	return embedded, tokens, errors.New("chunks still missing embeddings after storing every batch")
}

func runError(err error) error {
	if errors.Is(err, models.ErrNotFound) {
		return errRunDiscarded
	}
	return err
}

func (s *EmbeddingService) recordUsage(ctx context.Context, d *models.Document, res *openai.EmbeddingResult) {
	model := res.Model
	if model == "" {
		model = s.opts.Model
	}
	err := s.usage.Record(context.WithoutCancel(ctx), models.AIUsage{
		UserID: d.UserID, DocumentID: d.ID, Operation: models.OperationEmbedding, Model: model,
		Requests: res.Requests, PromptTokens: res.Usage.PromptTokens, CompletionTokens: res.Usage.CompletionTokens,
		TotalTokens: res.Usage.TotalTokens, CreatedAt: s.now(),
	})
	if err != nil {
		s.logger.WarnContext(ctx, "could not record AI usage", "document_id", d.ID, "err", err)
	}
}

// configurationError reports errors that every document would hit until
// the deployment is fixed: missing or rejected key, exhausted quota, or an
// unknown model.
func configurationError(err error) bool {
	if errors.Is(err, openai.ErrNotConfigured) || errors.Is(err, openai.ErrAuth) || errors.Is(err, openai.ErrQuota) {
		return true
	}
	var apiErr *openai.APIError
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.Code == "model_not_found")
}

// record reports a failed status update, ignoring documents that were
// deleted or changed meanwhile.
func (s *EmbeddingService) record(ctx context.Context, d *models.Document, err error) error {
	if err == nil || errors.Is(err, models.ErrNotFound) {
		return nil
	}
	return fmt.Errorf("update document %d embedding status: %w", d.ID, err)
}
