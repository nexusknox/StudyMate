package repository_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/repository"
	"github.com/nexusknox/studymate/internal/testutil"
)

func TestUsageRepository(t *testing.T) {
	db := testutil.TestDB(t)
	usage := repository.NewUsageRepository(db)
	docs := repository.NewDocumentRepository(db)
	ctx := context.Background()
	users := repository.NewUserRepository(db)
	alice := createUser(t, users, "alice@example.com")
	bob := createUser(t, users, "bob@example.com")
	d := newDocument(alice.ID, "notes")
	if err := docs.Create(ctx, d, 0); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, u := range []models.AIUsage{
		{UserID: alice.ID, DocumentID: d.ID, Operation: models.OperationEmbedding, Model: "emb", Requests: 2, PromptTokens: 100, TotalTokens: 100},
		{UserID: alice.ID, DocumentID: d.ID, Operation: models.OperationEmbedding, Model: "emb", Requests: 1, PromptTokens: 50, TotalTokens: 50},
		{UserID: alice.ID, Operation: models.OperationChat, Model: "chat", Requests: 1, PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		{UserID: alice.ID, Operation: models.OperationChat, Model: "chat", Requests: 1, TotalTokens: 999, CreatedAt: old},
		{UserID: bob.ID, Operation: models.OperationChat, Model: "chat", Requests: 1, TotalTokens: 7},
	} {
		if err := usage.Record(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := usage.Record(ctx, models.AIUsage{UserID: alice.ID, Operation: "other", Model: "m"}); err == nil {
		t.Error("unknown operation accepted")
	}

	totals, err := usage.TotalsForUser(ctx, alice.ID, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := []models.UsageTotal{
		{Operation: "chat", Model: "chat", Requests: 1, PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		{Operation: "embedding", Model: "emb", Requests: 3, PromptTokens: 150, TotalTokens: 150},
	}
	if fmt.Sprint(totals) != fmt.Sprint(want) {
		t.Errorf("totals = %+v, want %+v", totals, want)
	}

	// Deleting the document keeps its usage.
	if _, err := docs.DeleteForUser(ctx, alice.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	totals, _ = usage.TotalsForUser(ctx, alice.ID, time.Now().Add(-24*time.Hour))
	if len(totals) != 2 || totals[1].TotalTokens != 150 {
		t.Errorf("usage lost with the document: %+v", totals)
	}
}
