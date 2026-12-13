// Command server runs the StudyMate web application.
//
//	go run ./cmd/server
//
// Configuration comes from environment variables (see .env.example). A .env
// file in the working directory is loaded for local development; real
// environment variables take precedence.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nexusknox/studymate/internal/auth"
	"github.com/nexusknox/studymate/internal/config"
	"github.com/nexusknox/studymate/internal/database"
	"github.com/nexusknox/studymate/internal/handlers"
	"github.com/nexusknox/studymate/internal/jobs"
	"github.com/nexusknox/studymate/internal/logging"
	"github.com/nexusknox/studymate/internal/middleware"
	"github.com/nexusknox/studymate/internal/openai"
	"github.com/nexusknox/studymate/internal/render"
	"github.com/nexusknox/studymate/internal/repository"
	"github.com/nexusknox/studymate/internal/service"
	"github.com/nexusknox/studymate/internal/storage"
	"github.com/nexusknox/studymate/migrations"
	"github.com/nexusknox/studymate/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	if err := config.LoadDotEnv(".env"); err != nil && !errors.Is(err, config.ErrNoEnvFile) {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := logging.New(os.Stdout, cfg.App.LogLevel, cfg.App.IsProduction())
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := database.Open(ctx, database.Options{
		DSN:          cfg.DB.URL,
		MaxOpenConns: cfg.DB.MaxOpenConns,
		MaxIdleConns: cfg.DB.MaxIdleConns,
	})
	if err != nil {
		return err
	}
	defer db.Close()

	if err := database.CheckSchema(ctx, db, migrations.FS); err != nil {
		return err
	}

	// Wire dependencies explicitly: repositories -> services -> handlers.
	hasher, err := auth.NewPasswordHasher(auth.DefaultBcryptCost)
	if err != nil {
		return err
	}
	csrfSigner, err := auth.NewCSRF(cfg.Session.Secret)
	if err != nil {
		return err
	}
	renderer, err := render.New(web.Templates(), logger)
	if err != nil {
		return err
	}

	users := repository.NewUserRepository(db)
	sessions := repository.NewSessionRepository(db)
	authSvc := service.NewAuthService(users, sessions, hasher, cfg.Session.Duration, logger)
	accountSvc := service.NewAccountService(users, sessions, hasher, logger)

	files, err := storage.NewLocal(cfg.Storage.DocumentPath)
	if err != nil {
		return err
	}
	documents := repository.NewDocumentRepository(db)
	collections := repository.NewCollectionRepository(db)
	chunks := repository.NewChunkRepository(db)
	usage := repository.NewUsageRepository(db)
	embeddings := repository.NewEmbeddingRepository(db)

	// Search indexing (chunk embeddings) runs only with an API key. Without
	// one the app works as before and documents wait, marked pending.
	embedder, err := newEmbedder(ctx, cfg, embeddings, usage, logger)
	if err != nil {
		return err
	}
	notifyEmbedding := func() {}
	if embedder != nil {
		notifyEmbedding = embedder.workers.Notify
	}

	// Document processing runs in background workers inside this process.
	processor, err := service.NewProcessingService(repository.NewProcessingRepository(db), files,
		service.ProcessingOptions{
			ChunkSize:    cfg.Processing.ChunkSize,
			ChunkOverlap: cfg.Processing.ChunkOverlap,
			Timeout:      cfg.Processing.Timeout,
			MaxAttempts:  cfg.Processing.MaxAttempts,
			MaxPages:     cfg.Processing.MaxPages,
			MaxChars:     cfg.Processing.MaxChars,
		}, logger, service.WithQueueNotifier(notifyEmbedding))
	if err != nil {
		return err
	}
	workers := jobs.NewProcessingWorkers(processor, cfg.Processing.Workers, cfg.Processing.PollInterval, logger)

	documentSvc := service.NewDocumentService(documents, collections, chunks, files, cfg.Storage.MaxUploadBytes, logger,
		service.WithQueueNotifier(workers.Notify))
	collectionSvc := service.NewCollectionService(collections)
	indexingSvc := service.NewIndexingService(embeddings, embedder != nil, logger,
		service.WithQueueNotifier(notifyEmbedding))

	var h *handlers.Handlers
	csrf := middleware.NewCSRF(csrfSigner, cfg.App.IsProduction(), handlers.UploadRequestLimit(cfg.Storage.MaxUploadBytes), logger,
		func(w http.ResponseWriter, r *http.Request) { h.CSRFFailed(w, r) })
	h = handlers.New(handlers.Deps{
		Auth:           authSvc,
		Account:        accountSvc,
		Docs:           documentSvc,
		Collections:    collectionSvc,
		Indexing:       indexingSvc,
		Renderer:       renderer,
		Cookie:         middleware.SessionCookie{Name: cfg.Session.CookieName, Secure: cfg.App.IsProduction()},
		CSRF:           csrf,
		Logger:         logger,
		DB:             db,
		Production:     cfg.App.IsProduction(),
		MaxUploadBytes: cfg.Storage.MaxUploadBytes,
	})
	csrf.OnBodyTooLarge(h.BodyTooLarge)

	scheduler := jobs.NewScheduler(logger)
	scheduler.Add(jobs.SessionCleanupTask(authSvc, cfg.Session.CleanupInterval, logger))
	scheduler.Add(jobs.StaleDocumentRecoveryTask(processor, 5*time.Minute, workers.Notify))
	if embedder != nil {
		scheduler.Add(jobs.StaleEmbeddingRecoveryTask(embedder.service, 5*time.Minute, notifyEmbedding))
	}
	scheduler.Start(ctx)
	workers.Start(ctx)
	if embedder != nil {
		embedder.workers.Start(ctx)
	}

	srv := &http.Server{
		Addr:              cfg.App.Addr(),
		Handler:           h.Routes(web.Static()),
		ReadHeaderTimeout: 5 * time.Second,
		// Long enough for a maximum-size upload on a slow connection;
		// ReadHeaderTimeout still cuts off slow-header clients quickly.
		ReadTimeout:    2 * time.Minute,
		WriteTimeout:   60 * time.Second,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 1 << 20,
		ErrorLog:       slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("server starting", "addr", srv.Addr, "env", cfg.App.Env, "base_url", cfg.App.BaseURL,
			"document_storage", files.Root(), "processing_workers", cfg.Processing.Workers,
			"search_indexing", embedder != nil)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	scheduler.Wait()
	// Workers put any document they were processing back in the queue.
	workers.Wait()
	if embedder != nil {
		embedder.workers.Wait()
	}
	logger.Info("server stopped")
	return nil
}

// embedder bundles the embedding service and its workers.
type embedder struct {
	service *service.EmbeddingService
	workers *jobs.ProcessingWorkers
}

// newEmbedder builds the OpenAI client, embedding service and workers, or
// returns nil when no API key is configured. It refuses to start when the
// configured vector size differs from the database column, and queues
// documents embedded with a previous model for re-embedding.
func newEmbedder(ctx context.Context, cfg *config.Config, repo *repository.EmbeddingRepository,
	usage *repository.UsageRepository, logger *slog.Logger) (*embedder, error) {
	dims, err := repo.StorageDimensions(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.OpenAI.Enabled() {
		logger.Warn("OPENAI_API_KEY is not set: search indexing is disabled; documents are still processed " +
			"and will be indexed once a key is configured")
		return nil, nil
	}
	if cfg.OpenAI.EmbeddingDimensions != dims {
		return nil, fmt.Errorf("OPENAI_EMBEDDING_DIMENSIONS is %d but the database stores %d-dimensional vectors; "+
			"use %d (text-embedding-3 models can shorten their vectors) or add a migration that changes the column",
			cfg.OpenAI.EmbeddingDimensions, dims, dims)
	}
	aiLogger := logger.With("component", "openai")
	client, err := openai.New(openai.Options{
		APIKey:         cfg.OpenAI.APIKey,
		BaseURL:        cfg.OpenAI.BaseURL,
		Timeout:        cfg.OpenAI.Timeout,
		MaxRetries:     retries(cfg.OpenAI.MaxRetries),
		MaxBatchInputs: cfg.Embedding.BatchSize,
		Logger:         aiLogger,
	})
	if err != nil {
		return nil, err
	}
	svc, err := service.NewEmbeddingService(repo, client, usage, service.EmbeddingOptions{
		Model:       cfg.OpenAI.EmbeddingModel,
		Dimensions:  cfg.OpenAI.EmbeddingDimensions,
		BatchSize:   cfg.Embedding.BatchSize,
		MaxAttempts: cfg.Embedding.MaxAttempts,
		// A run stores a batch at least once per API call, so it is only
		// abandoned if one call (with all its retries) is overdue.
		StaleAfter: client.WorstCaseDuration() + 2*time.Minute,
	}, logger.With("component", "embedding"))
	if err != nil {
		return nil, err
	}
	if _, err := svc.QueueOutdated(ctx); err != nil {
		return nil, err
	}
	logger.Info("search indexing enabled", "model", cfg.OpenAI.EmbeddingModel, "dimensions", dims,
		"workers", cfg.Embedding.Workers, "base_url", cfg.OpenAI.BaseURL)
	workers := jobs.NewProcessingWorkers(svc, cfg.Embedding.Workers, cfg.Embedding.PollInterval,
		logger.With("queue", "embedding"))
	return &embedder{service: svc, workers: workers}, nil
}

// retries maps OPENAI_MAX_RETRIES to the client option, where 0 selects
// the client's default.
func retries(n int) int {
	if n == 0 {
		return openai.NoRetries
	}
	return n
}
