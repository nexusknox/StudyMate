package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/nexusknox/studymate/internal/chunk"
	"github.com/nexusknox/studymate/internal/extract"
	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/storage"
)

// ProcessingQueue is the persistence the document processor needs. See
// repository.ProcessingRepository for the state machine it implements.
type ProcessingQueue interface {
	ClaimNext(ctx context.Context, now time.Time) (*models.Document, error)
	Complete(ctx context.Context, d *models.Document, res models.ProcessingResult, at time.Time) error
	Fail(ctx context.Context, d *models.Document, message string) error
	Requeue(ctx context.Context, d *models.Document, message string) error
	RecoverStale(ctx context.Context, startedBefore time.Time, maxAttempts int, failMessage string) (int64, error)
}

// ProcessingOptions configure the document processor.
type ProcessingOptions struct {
	ChunkSize    int
	ChunkOverlap int
	// Timeout bounds the processing of one document.
	Timeout time.Duration
	// MaxAttempts is how often transient errors are retried.
	MaxAttempts int
	MaxPages    int
	MaxChars    int
}

// ExtractFunc extracts a document's text; extract.Extract in production.
type ExtractFunc func(ctx context.Context, fileType string, data []byte, lim extract.Limits) (*extract.Result, error)

// Outcome describes what ProcessNext did.
type Outcome int

const (
	// OutcomeIdle means there was nothing to process.
	OutcomeIdle Outcome = iota
	// OutcomeDone means a document was processed, successfully or with a
	// permanent failure recorded on the document.
	OutcomeDone
	// OutcomeRetry means a transient error occurred and the document was
	// put back in the queue; callers should back off before continuing.
	OutcomeRetry
)

// Messages stored on documents. They are shown to the document's owner,
// so they never contain internal error details.
const (
	msgTransientRetry = "A temporary problem interrupted processing. It will be retried automatically."
	msgInterrupted    = "Processing was interrupted repeatedly. Use Retry to try again."
	msgTruncated      = "This document is very long: only the first %s characters were processed."
	msgPagesTruncated = "Only the first %d pages were processed."
)

// ProcessingService turns uploaded documents into text chunks. It is driven
// by background workers (see package jobs) and never runs in a request.
//
// State machine (documents.status):
//
//	pending --claim--> processing --success--> ready
//	                              --permanent error--> failed --user retry--> pending
//	                              --transient error--> pending (until MaxAttempts, then failed)
//	                              --server stopped--> pending (recovered on restart)
type ProcessingService struct {
	queue   ProcessingQueue
	files   storage.Store
	opts    ProcessingOptions
	extract ExtractFunc
	logger  *slog.Logger
	now     func() time.Time
	// notify is called after a document's chunks are stored, to wake the
	// embedding workers.
	notify func()
}

// NewProcessingService validates the options and returns a processor.
func NewProcessingService(queue ProcessingQueue, files storage.Store, opts ProcessingOptions,
	logger *slog.Logger, options ...Option) (*ProcessingService, error) {
	if _, err := chunk.Split(nil, chunk.Options{Size: opts.ChunkSize, Overlap: opts.ChunkOverlap}); err != nil {
		return nil, err
	}
	if opts.Timeout <= 0 || opts.MaxAttempts < 1 {
		return nil, errors.New("processing: timeout and max attempts must be positive")
	}
	o := applyOptions(options)
	notify := o.notify
	if notify == nil {
		notify = func() {}
	}
	return &ProcessingService{queue: queue, files: files, opts: opts, extract: extract.Extract,
		logger: logger, now: o.now, notify: notify}, nil
}

// SetExtractor replaces the text extractor (used by tests).
func (s *ProcessingService) SetExtractor(fn ExtractFunc) { s.extract = fn }

// StaleAfter is how long a document may stay in 'processing' before it is
// considered abandoned by a stopped server.
func (s *ProcessingService) StaleAfter() time.Duration {
	return 2*s.opts.Timeout + time.Minute
}

// RecoverStale requeues (or fails, when out of attempts) documents that a
// stopped server left in 'processing'.
func (s *ProcessingService) RecoverStale(ctx context.Context) (int64, error) {
	n, err := s.queue.RecoverStale(ctx, s.now().Add(-s.StaleAfter()), s.opts.MaxAttempts, msgInterrupted)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		s.logger.InfoContext(ctx, "recovered interrupted documents", "count", n)
	}
	return n, nil
}

// processingError is a failure with a message for the document's owner.
type processingError struct {
	message   string
	permanent bool
	err       error
}

func (e *processingError) Error() string { return e.message + ": " + fmt.Sprint(e.err) }
func (e *processingError) Unwrap() error { return e.err }

func permanent(err error, message string) error {
	return &processingError{message: message, permanent: true, err: err}
}

// ProcessNext claims the oldest pending document and processes it. It
// returns an error only when the queue itself cannot be used.
func (s *ProcessingService) ProcessNext(ctx context.Context) (Outcome, error) {
	d, err := s.queue.ClaimNext(ctx, s.now())
	if errors.Is(err, models.ErrNotFound) {
		return OutcomeIdle, nil
	}
	if err != nil {
		return OutcomeIdle, fmt.Errorf("claim document: %w", err)
	}
	log := s.logger.With("document_id", d.ID, "user_id", d.UserID, "file_type", d.FileType, "attempt", d.ProcessingAttempts)
	start := time.Now()

	runCtx, cancel := context.WithTimeout(ctx, s.opts.Timeout)
	res, perr := s.process(runCtx, d)
	cancel()

	// Record the outcome even if ctx was cancelled (shutdown) or the run
	// timed out.
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancelSave()

	if perr == nil {
		err := s.queue.Complete(saveCtx, d, res, s.now())
		if errors.Is(err, models.ErrNotFound) {
			log.InfoContext(ctx, "document changed during processing; result discarded")
			return OutcomeDone, nil
		}
		if err == nil {
			log.InfoContext(ctx, "document processed", "chunks", len(res.Chunks), "chars", res.CharCount,
				"pages", res.PageCount, "duration_ms", time.Since(start).Milliseconds())
			s.notify()
			return OutcomeDone, nil
		}
		perr = err // database trouble: treat as transient below
	}

	var pe *processingError
	switch {
	case ctx.Err() != nil:
		// Shutting down: put the document back for the next start.
		log.InfoContext(ctx, "processing interrupted by shutdown; requeued")
		return OutcomeRetry, s.record(saveCtx, d, s.queue.Requeue(saveCtx, d, ""))
	case errors.As(perr, &pe) && pe.permanent:
		log.WarnContext(ctx, "document processing failed", "reason", pe.message, "err", pe.err)
		return OutcomeDone, s.record(saveCtx, d, s.queue.Fail(saveCtx, d, pe.message))
	case d.ProcessingAttempts < s.opts.MaxAttempts:
		log.WarnContext(ctx, "transient processing error; will retry", "err", perr)
		return OutcomeRetry, s.record(saveCtx, d, s.queue.Requeue(saveCtx, d, msgTransientRetry))
	default:
		log.ErrorContext(ctx, "document processing failed after retries", "err", perr)
		msg := fmt.Sprintf("Processing failed %d times because of a temporary problem. Use Retry to try again later.", d.ProcessingAttempts)
		return OutcomeDone, s.record(saveCtx, d, s.queue.Fail(saveCtx, d, msg))
	}
}

// record reports a failed status update, ignoring documents that were
// deleted or retried meanwhile.
func (s *ProcessingService) record(ctx context.Context, d *models.Document, err error) error {
	if err == nil || errors.Is(err, models.ErrNotFound) {
		return nil
	}
	return fmt.Errorf("update document %d status: %w", d.ID, err)
}

// process reads, verifies, extracts and chunks one document.
func (s *ProcessingService) process(ctx context.Context, d *models.Document) (models.ProcessingResult, error) {
	data, err := s.readFile(ctx, d)
	if err != nil {
		return models.ProcessingResult{}, err
	}

	ext, err := s.runExtract(ctx, d.FileType, data)
	if err != nil {
		return models.ProcessingResult{}, s.classifyExtractError(ctx, d.FileType, err)
	}

	segments := make([]chunk.Segment, len(ext.Blocks))
	for i, b := range ext.Blocks {
		segments[i] = chunk.Segment{Page: b.Page, Section: b.Section, Text: b.Text}
	}
	parts, err := chunk.Split(segments, chunk.Options{Size: s.opts.ChunkSize, Overlap: s.opts.ChunkOverlap})
	if err != nil {
		return models.ProcessingResult{}, err
	}
	if len(parts) == 0 {
		return models.ProcessingResult{}, permanent(extract.ErrNoText, noTextMessage(d.FileType))
	}

	res := models.ProcessingResult{PageCount: ext.PageCount, CharCount: ext.Chars, Chunks: make([]models.DocumentChunk, len(parts))}
	for i, p := range parts {
		res.Chunks[i] = models.DocumentChunk{
			DocumentID: d.ID, UserID: d.UserID, Index: p.Index, Content: p.Text,
			CharStart: p.CharStart, CharEnd: p.CharEnd, PageStart: p.PageStart, PageEnd: p.PageEnd,
			Section: p.Section,
		}
	}
	if ext.Truncated {
		if s.opts.MaxPages > 0 && ext.PageCount > s.opts.MaxPages {
			res.Notice = fmt.Sprintf(msgPagesTruncated, s.opts.MaxPages)
		} else {
			res.Notice = fmt.Sprintf(msgTruncated, formatCount(s.opts.MaxChars))
		}
	}
	return res, nil
}

// readFile loads the stored file and checks it against the size and
// checksum recorded at upload.
func (s *ProcessingService) readFile(ctx context.Context, d *models.Document) ([]byte, error) {
	f, err := s.files.Open(ctx, d.StorageKey)
	if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrInvalidKey) {
		return nil, permanent(err, "The stored file is missing. Delete this document and upload it again.")
	}
	if err != nil {
		return nil, fmt.Errorf("open stored file: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	data, err := io.ReadAll(io.TeeReader(io.LimitReader(f, d.SizeBytes+1), h))
	if err != nil {
		return nil, fmt.Errorf("read stored file: %w", err)
	}
	if int64(len(data)) != d.SizeBytes || hex.EncodeToString(h.Sum(nil)) != d.ChecksumSHA256 {
		return nil, permanent(errors.New("checksum mismatch"),
			"The stored file does not match the original upload. Delete this document and upload it again.")
	}
	return data, nil
}

// runExtract runs the extractor in its own goroutine so that a parser that
// ignores cancellation cannot hold the worker past the timeout. Panics are
// converted to errors.
func (s *ProcessingService) runExtract(ctx context.Context, fileType string, data []byte) (*extract.Result, error) {
	type result struct {
		res *extract.Result
		err error
	}
	ch := make(chan result, 1)
	lim := extract.Limits{MaxPages: s.opts.MaxPages, MaxChars: s.opts.MaxChars}
	go func() {
		defer func() {
			if v := recover(); v != nil {
				ch <- result{err: fmt.Errorf("%w: panic: %v", extract.ErrMalformed, v)}
			}
		}()
		r, err := s.extract(ctx, fileType, data, lim)
		ch <- result{r, err}
	}()
	select {
	case r := <-ch:
		return r.res, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *ProcessingService) classifyExtractError(ctx context.Context, fileType string, err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded:
		return permanent(err, fmt.Sprintf("Processing took longer than %s and was stopped. "+
			"Try splitting the document into smaller files.", s.opts.Timeout))
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, extract.ErrNoText):
		return permanent(err, noTextMessage(fileType))
	case errors.Is(err, extract.ErrEncrypted):
		return permanent(err, "The file is password-protected. Remove the password, then upload it again.")
	case errors.Is(err, extract.ErrTooLarge):
		return permanent(err, "The file's contents are too large to process safely.")
	case errors.Is(err, extract.ErrMalformed):
		return permanent(err, "The file could not be read. It may be damaged or saved in an unusual format; "+
			"try saving it again (for example with \"Save as\" or \"Export to PDF\") and upload the new file.")
	case errors.Is(err, extract.ErrUnsupported):
		return permanent(err, "This file type cannot be processed.")
	}
	// Anything else is unexpected; treat it as permanent so a bad file
	// cannot loop through the retry budget, and keep the details in logs.
	return permanent(err, "The file could not be processed.")
}

func noTextMessage(fileType string) string {
	if fileType == "pdf" {
		return "No text was found in this PDF. If it is a scan or a photo of pages, it needs text " +
			"recognition (OCR), which StudyMate does not support yet."
	}
	return "No text was found in this document."
}

// formatCount renders 5000000 as "5,000,000".
func formatCount(n int) string {
	s := fmt.Sprint(n)
	var out []byte
	for i := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	return string(out)
}
