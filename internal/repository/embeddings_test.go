package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/repository"
	"github.com/nexusknox/studymate/internal/testutil"
)

const dims = 1536

// vec returns a vector with the given leading components and zeros after.
func vec(lead ...float32) []float32 {
	v := make([]float32, dims)
	copy(v, lead)
	return v
}

// processedDocument creates a document and runs it through text
// processing with the given chunk texts, leaving it waiting for embeddings.
func processedDocument(t *testing.T, db *sql.DB, userID int64, title string, texts ...string) *models.Document {
	t.Helper()
	ctx := context.Background()
	d := newDocument(userID, title)
	if err := repository.NewDocumentRepository(db).Create(ctx, d, 0); err != nil {
		t.Fatal(err)
	}
	// Make this document the only pending one, then process it.
	if _, err := db.ExecContext(ctx, `UPDATE documents SET status = 'failed' WHERE status = 'pending' AND id <> $1`, d.ID); err != nil {
		t.Fatal(err)
	}
	q := repository.NewProcessingRepository(db)
	claimed, err := q.ClaimNext(ctx, time.Now())
	if err != nil || claimed.ID != d.ID {
		t.Fatalf("claim for processing: %v", err)
	}
	res := models.ProcessingResult{CharCount: 10 * len(texts)}
	for i, text := range texts {
		res.Chunks = append(res.Chunks, models.DocumentChunk{Index: i, Content: text, CharStart: i * 10, CharEnd: i*10 + 10})
	}
	if err := q.Complete(ctx, claimed, res, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := repository.NewDocumentRepository(db).GetForUser(ctx, userID, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// embedAll claims the next document and stores the given vectors for its
// chunks in order, then completes it.
func embedAll(t *testing.T, repo *repository.EmbeddingRepository, model string, vectors ...[]float32) *models.Document {
	t.Helper()
	ctx := context.Background()
	d, err := repo.ClaimNext(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := repo.PendingChunks(ctx, d.ID, 100)
	if err != nil || len(chunks) != len(vectors) {
		t.Fatalf("pending chunks = %d (%v), want %d", len(chunks), err, len(vectors))
	}
	var embs []models.ChunkEmbedding
	for i, c := range chunks {
		embs = append(embs, models.ChunkEmbedding{ChunkID: c.ID, Vector: vectors[i]})
	}
	if err := repo.SaveEmbeddings(ctx, d, model, embs, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := repo.Complete(ctx, d, model, dims, time.Now()); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestEmbeddingQueueLifecycle(t *testing.T) {
	db := testutil.TestDB(t)
	repo := repository.NewEmbeddingRepository(db)
	docs := repository.NewDocumentRepository(db)
	ctx := context.Background()
	alice := createUser(t, repository.NewUserRepository(db), "alice@example.com")

	if n, err := repo.StorageDimensions(ctx); err != nil || n != dims {
		t.Fatalf("StorageDimensions = %d, %v", n, err)
	}

	unprocessed := newDocument(alice.ID, "unprocessed")
	if err := docs.Create(ctx, unprocessed, 0); err != nil {
		t.Fatal(err)
	}
	if unprocessed.EmbeddingStatus != models.EmbeddingNone {
		t.Errorf("new document embedding status = %q", unprocessed.EmbeddingStatus)
	}
	if _, err := repo.ClaimNext(ctx, time.Now()); !errors.Is(err, models.ErrNotFound) {
		t.Fatalf("documents without chunks must not be claimed: %v", err)
	}

	d := processedDocument(t, db, alice.ID, "notes", "alpha", "beta")
	if d.EmbeddingStatus != models.EmbeddingPending {
		t.Fatalf("processed document embedding status = %q, want pending", d.EmbeddingStatus)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	claimed, err := repo.ClaimNext(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.ID != d.ID || claimed.EmbeddingStatus != models.EmbeddingProcessing || claimed.EmbeddingAttempts != 1 ||
		claimed.EmbeddingStartedAt == nil || !claimed.EmbeddingStartedAt.Equal(now) {
		t.Fatalf("claimed: %+v", claimed)
	}
	if _, err := repo.ClaimNext(ctx, now); !errors.Is(err, models.ErrNotFound) {
		t.Fatalf("second claim: %v", err)
	}

	pending, err := repo.PendingChunks(ctx, d.ID, 1)
	if err != nil || len(pending) != 1 || pending[0].Content != "alpha" {
		t.Fatalf("pending chunks: %+v %v", pending, err)
	}
	later := now.Add(time.Minute)
	if err := repo.SaveEmbeddings(ctx, claimed, "model-a", []models.ChunkEmbedding{{ChunkID: pending[0].ID, Vector: vec(1)}}, later); err != nil {
		t.Fatal(err)
	}
	got, _ := docs.GetForUser(ctx, alice.ID, d.ID)
	if got.EmbeddingModel != "model-a" || got.EmbeddingDimensions != dims || !got.EmbeddingStartedAt.Equal(later) {
		t.Errorf("after first batch: model=%q dims=%d started=%v", got.EmbeddingModel, got.EmbeddingDimensions, got.EmbeddingStartedAt)
	}

	if err := repo.Complete(ctx, claimed, "model-a", dims, now); !errors.Is(err, models.ErrNotFound) {
		t.Fatalf("Complete with a chunk missing its embedding: %v", err)
	}
	pending, _ = repo.PendingChunks(ctx, d.ID, 10)
	if len(pending) != 1 || pending[0].Content != "beta" {
		t.Fatalf("remaining chunks: %+v", pending)
	}
	if err := repo.SaveEmbeddings(ctx, claimed, "model-a", []models.ChunkEmbedding{{ChunkID: pending[0].ID, Vector: vec(0, 1)}}, later); err != nil {
		t.Fatal(err)
	}
	if err := repo.Complete(ctx, claimed, "model-a", dims, later); err != nil {
		t.Fatal(err)
	}
	got, _ = docs.GetForUser(ctx, alice.ID, d.ID)
	if got.EmbeddingStatus != models.EmbeddingReady || got.EmbeddedAt == nil || got.EmbeddingStartedAt != nil {
		t.Errorf("ready document: %+v", got)
	}

	// The run is over: further writes from it are rejected.
	if err := repo.SaveEmbeddings(ctx, claimed, "model-a", []models.ChunkEmbedding{{ChunkID: pending[0].ID, Vector: vec(1)}}, later); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("save after completion: %v", err)
	}
	if err := repo.Fail(ctx, claimed, "x"); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("fail after completion: %v", err)
	}
	if err := repo.RetryForUser(ctx, alice.ID, d.ID); !errors.Is(err, models.ErrInvalidState) {
		t.Errorf("retry of ready embeddings: %v", err)
	}
}

func TestEmbeddingRequeueFailAndRetry(t *testing.T) {
	db := testutil.TestDB(t)
	repo := repository.NewEmbeddingRepository(db)
	docs := repository.NewDocumentRepository(db)
	ctx := context.Background()
	users := repository.NewUserRepository(db)
	alice := createUser(t, users, "alice@example.com")
	bob := createUser(t, users, "bob@example.com")
	d := processedDocument(t, db, alice.ID, "notes", "alpha")

	claimed, _ := repo.ClaimNext(ctx, time.Now())
	if err := repo.Requeue(ctx, claimed, "paused", false); err != nil {
		t.Fatal(err)
	}
	got, _ := docs.GetForUser(ctx, alice.ID, d.ID)
	if got.EmbeddingStatus != models.EmbeddingPending || got.EmbeddingAttempts != 0 || got.EmbeddingMessage != "paused" {
		t.Errorf("requeue without counting: %+v", got)
	}
	if err := repo.Requeue(ctx, claimed, "again", true); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("second requeue of the same run: %v", err)
	}

	claimed, _ = repo.ClaimNext(ctx, time.Now())
	if err := repo.Requeue(ctx, claimed, "temporary", true); err != nil {
		t.Fatal(err)
	}
	claimed, _ = repo.ClaimNext(ctx, time.Now())
	if claimed.EmbeddingAttempts != 2 {
		t.Errorf("attempts after a counted requeue = %d, want 2", claimed.EmbeddingAttempts)
	}
	if err := repo.Fail(ctx, claimed, "Too long."); err != nil {
		t.Fatal(err)
	}
	got, _ = docs.GetForUser(ctx, alice.ID, d.ID)
	if got.EmbeddingStatus != models.EmbeddingFailed || got.EmbeddingMessage != "Too long." {
		t.Errorf("failed: %+v", got)
	}

	if err := repo.RetryForUser(ctx, bob.ID, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("retry by another user: %v", err)
	}
	if err := repo.RetryForUser(ctx, alice.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.RetryForUser(ctx, alice.ID, d.ID); err != nil {
		t.Errorf("retrying pending embeddings should be a no-op: %v", err)
	}
	got, _ = docs.GetForUser(ctx, alice.ID, d.ID)
	if got.EmbeddingStatus != models.EmbeddingPending || got.EmbeddingAttempts != 0 || got.EmbeddingMessage != "" {
		t.Errorf("retried: %+v", got)
	}
}

func TestReprocessingReplacesEmbeddings(t *testing.T) {
	db := testutil.TestDB(t)
	repo := repository.NewEmbeddingRepository(db)
	docs := repository.NewDocumentRepository(db)
	ctx := context.Background()
	alice := createUser(t, repository.NewUserRepository(db), "alice@example.com")
	d := processedDocument(t, db, alice.ID, "notes", "alpha", "beta")
	embedAll(t, repo, "model-a", vec(1), vec(0, 1))

	// A second embedding run is in progress when the document is
	// processed again (e.g. a retry after a later failure).
	if _, err := db.ExecContext(ctx, `UPDATE documents SET embedding_status = 'pending' WHERE id = $1`, d.ID); err != nil {
		t.Fatal(err)
	}
	stale, _ := repo.ClaimNext(ctx, time.Now())
	if _, err := db.ExecContext(ctx, `UPDATE documents SET status = 'failed' WHERE id = $1`, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := docs.RetryForUser(ctx, alice.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	q := repository.NewProcessingRepository(db)
	claimed, err := q.ClaimNext(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Complete(ctx, claimed, models.ProcessingResult{CharCount: 5,
		Chunks: []models.DocumentChunk{{Index: 0, Content: "gamma", CharStart: 0, CharEnd: 5}}}, time.Now()); err != nil {
		t.Fatal(err)
	}

	got, _ := docs.GetForUser(ctx, alice.ID, d.ID)
	if got.EmbeddingStatus != models.EmbeddingPending || got.EmbeddingModel != "" || got.EmbeddingAttempts != 0 || got.EmbeddedAt != nil {
		t.Errorf("embedding state after reprocessing: %+v", got)
	}
	var embedded int
	db.QueryRowContext(ctx, `SELECT count(*) FROM document_chunks WHERE document_id = $1 AND embedding IS NOT NULL`, d.ID).Scan(&embedded)
	if embedded != 0 {
		t.Errorf("%d old embeddings survived reprocessing", embedded)
	}
	if err := repo.SaveEmbeddings(ctx, stale, "model-a", []models.ChunkEmbedding{{ChunkID: 1, Vector: vec(1)}}, time.Now()); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("stale run wrote after reprocessing: %v", err)
	}
	pending, _ := repo.PendingChunks(ctx, d.ID, 10)
	if len(pending) != 1 || pending[0].Content != "gamma" {
		t.Errorf("chunks to embed after reprocessing: %+v", pending)
	}
}

func TestEmbeddingRecoverStale(t *testing.T) {
	db := testutil.TestDB(t)
	repo := repository.NewEmbeddingRepository(db)
	docs := repository.NewDocumentRepository(db)
	ctx := context.Background()
	alice := createUser(t, repository.NewUserRepository(db), "alice@example.com")
	base := time.Now().UTC().Truncate(time.Second)

	retryable := processedDocument(t, db, alice.ID, "retryable", "a")
	if _, err := repo.ClaimNext(ctx, base.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	exhausted := processedDocument(t, db, alice.ID, "exhausted", "b")
	if _, err := db.ExecContext(ctx, `UPDATE documents SET embedding_attempts = 2 WHERE id = $1`, exhausted.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimNext(ctx, base.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	fresh := processedDocument(t, db, alice.ID, "fresh", "c")
	if _, err := repo.ClaimNext(ctx, base); err != nil {
		t.Fatal(err)
	}

	n, err := repo.RecoverStale(ctx, base.Add(-time.Minute), 3, "Interrupted.")
	if err != nil || n != 2 {
		t.Fatalf("recovered %d (%v), want 2", n, err)
	}
	for _, tc := range []struct {
		id     int64
		status models.EmbeddingStatus
		msg    string
	}{
		{retryable.ID, models.EmbeddingPending, ""},
		{exhausted.ID, models.EmbeddingFailed, "Interrupted."},
		{fresh.ID, models.EmbeddingProcessing, ""},
	} {
		got, _ := docs.GetForUser(ctx, alice.ID, tc.id)
		if got.EmbeddingStatus != tc.status || got.EmbeddingMessage != tc.msg {
			t.Errorf("document %d: status=%q message=%q, want %q %q", tc.id, got.EmbeddingStatus, got.EmbeddingMessage, tc.status, tc.msg)
		}
	}
}

func TestQueueOutdatedAndClearEmbeddings(t *testing.T) {
	db := testutil.TestDB(t)
	repo := repository.NewEmbeddingRepository(db)
	docs := repository.NewDocumentRepository(db)
	ctx := context.Background()
	alice := createUser(t, repository.NewUserRepository(db), "alice@example.com")
	d := processedDocument(t, db, alice.ID, "notes", "alpha")
	embedAll(t, repo, "model-a", vec(1))

	if n, err := repo.QueueOutdated(ctx, "model-a", dims); err != nil || n != 0 {
		t.Fatalf("up-to-date documents queued: %d %v", n, err)
	}
	if n, err := repo.QueueOutdated(ctx, "model-b", dims); err != nil || n != 1 {
		t.Fatalf("QueueOutdated = %d %v, want 1", n, err)
	}
	claimed, err := repo.ClaimNext(ctx, time.Now())
	if err != nil || claimed.ID != d.ID || claimed.EmbeddingModel != "model-a" {
		t.Fatalf("claim outdated: %+v %v", claimed, err)
	}
	if err := repo.ClearEmbeddings(ctx, claimed); err != nil {
		t.Fatal(err)
	}
	pending, _ := repo.PendingChunks(ctx, d.ID, 10)
	got, _ := docs.GetForUser(ctx, alice.ID, d.ID)
	if len(pending) != 1 || got.EmbeddingModel != "" || got.EmbeddingDimensions != 0 {
		t.Errorf("after clearing: pending=%d model=%q dims=%d", len(pending), got.EmbeddingModel, got.EmbeddingDimensions)
	}
	// Cleared documents are not queued again on the next start.
	if err := repo.Fail(ctx, claimed, "x"); err != nil {
		t.Fatal(err)
	}
	if n, _ := repo.QueueOutdated(ctx, "model-b", dims); n != 0 {
		t.Errorf("cleared document queued again")
	}
}

func TestSearchSimilar(t *testing.T) {
	db := testutil.TestDB(t)
	repo := repository.NewEmbeddingRepository(db)
	ctx := context.Background()
	users := repository.NewUserRepository(db)
	alice := createUser(t, users, "alice@example.com")
	bob := createUser(t, users, "bob@example.com")

	processedDocument(t, db, alice.ID, "biology", "cells", "mitochondria", "ribosomes")
	embedAll(t, repo, "model-a", vec(1, 0, 0), vec(0.9, 0.1, 0), vec(0, 0, 1))
	processedDocument(t, db, bob.ID, "bob's notes", "secret")
	embedAll(t, repo, "model-a", vec(1, 0, 0))
	processedDocument(t, db, alice.ID, "old model", "stale")
	embedAll(t, repo, "model-old", vec(1, 0, 0))

	matches, err := repo.SearchSimilar(ctx, alice.ID, vec(1, 0, 0), "model-a", 2)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range matches {
		got = append(got, fmt.Sprintf("%s/%s", m.DocumentTitle, m.Chunk.Content))
		if m.Chunk.UserID != alice.ID {
			t.Errorf("match from another user: %+v", m)
		}
	}
	if fmt.Sprint(got) != "[biology/cells biology/mitochondria]" {
		t.Errorf("nearest chunks = %v", got)
	}
	if matches[0].Distance > 1e-6 || matches[1].Distance <= matches[0].Distance {
		t.Errorf("distances not ascending from 0: %v %v", matches[0].Distance, matches[1].Distance)
	}

	all, err := repo.SearchSimilar(ctx, alice.ID, vec(0, 0, 1), "model-a", 10)
	if err != nil || len(all) != 3 || all[0].Chunk.Content != "ribosomes" {
		t.Errorf("all of alice's model-a chunks, nearest first: %+v %v", all, err)
	}
	if none, err := repo.SearchSimilar(ctx, bob.ID, vec(1), "model-old", 10); err != nil || len(none) != 0 {
		t.Errorf("bob has no model-old chunks: %+v %v", none, err)
	}
	if _, err := repo.SearchSimilar(ctx, alice.ID, nil, "model-a", 10); err == nil {
		t.Error("empty query vector accepted")
	}
}

func TestSearchSimilarUsesHNSWIndex(t *testing.T) {
	db := testutil.TestDB(t)
	ctx := context.Background()
	var def string
	if err := db.QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes WHERE indexname = 'document_chunks_embedding_idx'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	if want := "USING hnsw (embedding vector_cosine_ops)"; !strings.Contains(def, want) {
		t.Errorf("index definition %q lacks %q", def, want)
	}
}

func TestVectorLiteral(t *testing.T) {
	got, err := repository.VectorLiteral([]float32{1, -0.5, 3e-05})
	if err != nil || got != "[1,-0.5,3e-05]" {
		t.Errorf("VectorLiteral = %q, %v", got, err)
	}
	if _, err := repository.VectorLiteral(nil); err == nil {
		t.Error("empty vector accepted")
	}
}
