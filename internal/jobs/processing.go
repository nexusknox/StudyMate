package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nexusknox/studymate/internal/service"
)

// Processor processes one queued document per call. Both the document
// processing service and the embedding service implement it, so the same
// worker pool drives both queues.
type Processor interface {
	ProcessNext(ctx context.Context) (service.Outcome, error)
}

// ProcessingWorkers runs a fixed number of goroutines that drain the
// document processing queue. Idle workers poll the database at a slow
// interval; Notify wakes them at once when new work is queued, so uploads
// start processing immediately without busy polling.
type ProcessingWorkers struct {
	proc    Processor
	workers int
	poll    time.Duration
	wake    chan struct{}
	logger  *slog.Logger
	wg      sync.WaitGroup
}

func NewProcessingWorkers(proc Processor, workers int, poll time.Duration, logger *slog.Logger) *ProcessingWorkers {
	if workers < 1 {
		workers = 1
	}
	return &ProcessingWorkers{proc: proc, workers: workers, poll: poll,
		wake: make(chan struct{}, workers), logger: logger}
}

// Notify wakes idle workers to look for work. It never blocks.
func (w *ProcessingWorkers) Notify() {
	for i := 0; i < w.workers; i++ {
		select {
		case w.wake <- struct{}{}:
		default:
			return
		}
	}
}

// Start launches the workers. They stop when ctx is cancelled; a document
// in progress is put back in the queue by the processor.
func (w *ProcessingWorkers) Start(ctx context.Context) {
	for i := 0; i < w.workers; i++ {
		w.wg.Add(1)
		go w.loop(ctx, i)
	}
}

// Wait blocks until all workers have exited.
func (w *ProcessingWorkers) Wait() { w.wg.Wait() }

func (w *ProcessingWorkers) loop(ctx context.Context, id int) {
	defer w.wg.Done()
	log := w.logger.With("worker", id)
	for {
		outcome, err := w.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		switch {
		case err != nil:
			log.Error("background worker error", "err", err)
			if !w.sleep(ctx, w.poll, false) {
				return
			}
		case outcome == service.OutcomeDone:
			// More work may be waiting; look again immediately.
		case outcome == service.OutcomeRetry:
			// Back off so a transient problem has time to clear.
			if !w.sleep(ctx, w.poll, false) {
				return
			}
		default: // idle
			if !w.sleep(ctx, w.poll, true) {
				return
			}
		}
	}
}

func (w *ProcessingWorkers) runOnce(ctx context.Context) (outcome service.Outcome, err error) {
	defer func() {
		if v := recover(); v != nil {
			outcome, err = service.OutcomeIdle, fmt.Errorf("panic: %v", v)
		}
	}()
	return w.proc.ProcessNext(ctx)
}

// sleep waits for d (or a wake-up, when wakeable). It returns false when
// ctx is cancelled.
func (w *ProcessingWorkers) sleep(ctx context.Context, d time.Duration, wakeable bool) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	var wake <-chan struct{}
	if wakeable {
		wake = w.wake
	}
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-wake:
	}
	return true
}

// StaleRecoverer requeues documents abandoned by a stopped server.
type StaleRecoverer interface {
	RecoverStale(ctx context.Context) (int64, error)
}

// StaleDocumentRecoveryTask returns a task that recovers documents stuck in
// processing. It runs once at startup and then every interval.
func StaleDocumentRecoveryTask(r StaleRecoverer, interval time.Duration, onRecovered func()) Task {
	return staleRecoveryTask("stale-document-recovery", r, interval, onRecovered)
}

// StaleEmbeddingRecoveryTask returns a task that recovers embedding runs
// abandoned by a stopped server. It runs once at startup and then every
// interval.
func StaleEmbeddingRecoveryTask(r StaleRecoverer, interval time.Duration, onRecovered func()) Task {
	return staleRecoveryTask("stale-embedding-recovery", r, interval, onRecovered)
}

func staleRecoveryTask(name string, r StaleRecoverer, interval time.Duration, onRecovered func()) Task {
	return Task{
		Name:     name,
		Interval: interval,
		Timeout:  time.Minute,
		Run: func(ctx context.Context) error {
			n, err := r.RecoverStale(ctx)
			if err != nil {
				return err
			}
			if n > 0 && onRecovered != nil {
				onRecovered()
			}
			return nil
		},
	}
}
