package repository_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/repository"
	"github.com/nexusknox/studymate/internal/testutil"
)

func createUser(t *testing.T, repo *repository.UserRepository, email string) *models.User {
	t.Helper()
	u := newUser(email)
	if err := repo.Create(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	return u
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func newDocument(userID int64, title string) *models.Document {
	return &models.Document{
		UserID:           userID,
		Title:            title,
		OriginalFilename: title + ".pdf",
		StorageKey:       fmt.Sprintf("%d/%s", userID, randomHex(16)),
		FileType:         "pdf",
		ContentType:      "application/pdf",
		SizeBytes:        1234,
		ChecksumSHA256:   randomHex(32),
	}
}

func TestDocumentRepository(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	repo := repository.NewDocumentRepository(db)
	ctx := context.Background()
	alice := createUser(t, users, "alice@example.com")
	bob := createUser(t, users, "bob@example.com")

	d := newDocument(alice.ID, "Biology notes")
	if err := repo.Create(ctx, d, 0); err != nil {
		t.Fatal(err)
	}
	if d.ID == 0 || d.CreatedAt.IsZero() || d.Status != models.StatusPending {
		t.Fatalf("defaults not populated: %+v", d)
	}

	got, err := repo.GetForUser(ctx, alice.ID, d.ID)
	if err != nil || got.Title != "Biology notes" || got.StorageKey != d.StorageKey ||
		got.ChecksumSHA256 != d.ChecksumSHA256 || got.ProcessedAt != nil {
		t.Fatalf("GetForUser: %+v %v", got, err)
	}

	// Another user's document is indistinguishable from a missing one.
	if _, err := repo.GetForUser(ctx, bob.ID, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob read alice's document: %v", err)
	}
	if err := repo.UpdateTitle(ctx, bob.ID, d.ID, "hijacked"); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob renamed alice's document: %v", err)
	}
	if _, err := repo.DeleteForUser(ctx, bob.ID, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob deleted alice's document: %v", err)
	}

	time.Sleep(5 * time.Millisecond)
	if err := repo.UpdateTitle(ctx, alice.ID, d.ID, "Cell biology"); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.GetForUser(ctx, alice.ID, d.ID)
	if got.Title != "Cell biology" || !got.UpdatedAt.After(got.CreatedAt) {
		t.Errorf("rename not persisted: %+v", got)
	}

	deleted, err := repo.DeleteForUser(ctx, alice.ID, d.ID)
	if err != nil || deleted.StorageKey != d.StorageKey {
		t.Fatalf("DeleteForUser: %+v %v", deleted, err)
	}
	if _, err := repo.GetForUser(ctx, alice.ID, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Error("document should be gone")
	}
}

func TestDocumentConstraints(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	repo := repository.NewDocumentRepository(db)
	ctx := context.Background()
	u := createUser(t, users, "c@example.com")

	bad := map[string]func(d *models.Document){
		"traversal key":  func(d *models.Document) { d.StorageKey = "../etc/passwd" },
		"named key":      func(d *models.Document) { d.StorageKey = fmt.Sprintf("%d/notes.pdf", u.ID) },
		"file type":      func(d *models.Document) { d.FileType = "exe" },
		"empty title":    func(d *models.Document) { d.Title = "" },
		"zero size":      func(d *models.Document) { d.SizeBytes = 0 },
		"checksum":       func(d *models.Document) { d.ChecksumSHA256 = "xyz" },
		"empty filename": func(d *models.Document) { d.OriginalFilename = "" },
	}
	for name, mutate := range bad {
		d := newDocument(u.ID, "x")
		mutate(d)
		if err := repo.Create(ctx, d, 0); err == nil {
			t.Errorf("%s: expected constraint violation", name)
		}
	}

	d := newDocument(u.ID, "dup")
	if err := repo.Create(ctx, d, 0); err != nil {
		t.Fatal(err)
	}
	dup := newDocument(u.ID, "dup2")
	dup.StorageKey = d.StorageKey
	if err := repo.Create(ctx, dup, 0); err == nil {
		t.Error("storage keys must be unique")
	}
	if _, err := db.ExecContext(ctx, `UPDATE documents SET status = 'bogus' WHERE id = $1`, d.ID); err == nil {
		t.Error("invalid status accepted")
	}
}

func TestDocumentListFilters(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	repo := repository.NewDocumentRepository(db)
	cols := repository.NewCollectionRepository(db)
	ctx := context.Background()
	alice := createUser(t, users, "alice@example.com")
	bob := createUser(t, users, "bob@example.com")

	chem := &models.Collection{UserID: alice.ID, Name: "Chemistry"}
	if err := cols.Create(ctx, chem); err != nil {
		t.Fatal(err)
	}
	titles := []string{"Organic chemistry", "Physics 100%", "History_essay"}
	for i, title := range titles {
		collection := int64(0)
		if i == 0 {
			collection = chem.ID
		}
		if err := repo.Create(ctx, newDocument(alice.ID, title), collection); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Create(ctx, newDocument(bob.ID, "Bob's chemistry"), 0); err != nil {
		t.Fatal(err)
	}

	titlesOf := func(docs []models.Document) string {
		var s []string
		for _, d := range docs {
			s = append(s, d.Title)
		}
		return strings.Join(s, ",")
	}
	cases := []struct {
		filter repository.DocumentFilter
		want   string
	}{
		{repository.DocumentFilter{}, "History_essay,Physics 100%,Organic chemistry"},
		{repository.DocumentFilter{Query: "CHEM"}, "Organic chemistry"},
		{repository.DocumentFilter{Query: "%"}, "Physics 100%"}, // wildcards are literal
		{repository.DocumentFilter{Query: "_"}, "History_essay"},
		{repository.DocumentFilter{CollectionID: chem.ID}, "Organic chemistry"},
		{repository.DocumentFilter{Limit: 1}, "History_essay"},
	}
	for _, c := range cases {
		docs, err := repo.ListForUser(ctx, alice.ID, c.filter)
		if err != nil {
			t.Fatal(err)
		}
		if got := titlesOf(docs); got != c.want {
			t.Errorf("filter %+v: got %q, want %q", c.filter, got, c.want)
		}
	}
	// Bob filtering by alice's collection sees nothing.
	if docs, _ := repo.ListForUser(ctx, bob.ID, repository.DocumentFilter{CollectionID: chem.ID}); len(docs) != 0 {
		t.Errorf("bob listed alice's collection: %v", titlesOf(docs))
	}

	// Uploading straight into someone else's collection is refused.
	if err := repo.Create(ctx, newDocument(bob.ID, "sneaky"), chem.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("create into foreign collection: %v", err)
	}
	if docs, _ := repo.ListForUser(ctx, bob.ID, repository.DocumentFilter{}); len(docs) != 1 {
		t.Errorf("failed create left a document behind: %d", len(docs))
	}
}

func TestCollectionRepository(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	docs := repository.NewDocumentRepository(db)
	repo := repository.NewCollectionRepository(db)
	ctx := context.Background()
	alice := createUser(t, users, "alice@example.com")
	bob := createUser(t, users, "bob@example.com")

	bio := &models.Collection{UserID: alice.ID, Name: "Biology", Description: "BIO 101"}
	if err := repo.Create(ctx, bio); err != nil || bio.ID == 0 {
		t.Fatalf("create: %v", err)
	}
	if err := repo.Create(ctx, &models.Collection{UserID: alice.ID, Name: "biology"}); !errors.Is(err, models.ErrDuplicateCollection) {
		t.Errorf("case-insensitive duplicate: %v", err)
	}
	// Names are unique per user only.
	bobBio := &models.Collection{UserID: bob.ID, Name: "Biology"}
	if err := repo.Create(ctx, bobBio); err != nil {
		t.Fatalf("bob's collection: %v", err)
	}
	art := &models.Collection{UserID: alice.ID, Name: "Art"}
	if err := repo.Create(ctx, art); err != nil {
		t.Fatal(err)
	}

	d1, d2 := newDocument(alice.ID, "Cells"), newDocument(alice.ID, "Genes")
	bobDoc := newDocument(bob.ID, "Bob")
	for _, d := range []*models.Document{d1, d2, bobDoc} {
		if err := docs.Create(ctx, d, 0); err != nil {
			t.Fatal(err)
		}
	}

	for _, d := range []*models.Document{d1, d2, d1} { // second add of d1 is a no-op
		if err := repo.AddDocument(ctx, alice.ID, bio.ID, d.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Cross-user links are rejected by the composite foreign keys.
	if err := repo.AddDocument(ctx, alice.ID, bio.ID, bobDoc.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("alice added bob's document: %v", err)
	}
	if err := repo.AddDocument(ctx, bob.ID, bio.ID, bobDoc.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob used alice's collection: %v", err)
	}

	list, err := repo.ListForUser(ctx, alice.ID)
	if err != nil || len(list) != 2 || list[0].Name != "Art" || list[1].Name != "Biology" ||
		list[0].DocumentCount != 0 || list[1].DocumentCount != 2 {
		t.Fatalf("ListForUser: %+v %v", list, err)
	}
	got, err := repo.GetForUser(ctx, alice.ID, bio.ID)
	if err != nil || got.DocumentCount != 2 || got.Description != "BIO 101" {
		t.Fatalf("GetForUser: %+v %v", got, err)
	}
	if _, err := repo.GetForUser(ctx, bob.ID, bio.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob read alice's collection: %v", err)
	}
	in, err := repo.ListForDocument(ctx, alice.ID, d1.ID)
	if err != nil || len(in) != 1 || in[0].ID != bio.ID {
		t.Fatalf("ListForDocument: %+v %v", in, err)
	}
	if in, _ := repo.ListForDocument(ctx, bob.ID, d1.ID); len(in) != 0 {
		t.Error("bob listed collections of alice's document")
	}

	if err := repo.Update(ctx, alice.ID, art.ID, "BIOLOGY", ""); !errors.Is(err, models.ErrDuplicateCollection) {
		t.Errorf("rename to duplicate: %v", err)
	}
	if err := repo.Update(ctx, bob.ID, art.ID, "Mine", ""); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob renamed alice's collection: %v", err)
	}
	if err := repo.Update(ctx, alice.ID, art.ID, "Art history", "Renaissance"); err != nil {
		t.Fatal(err)
	}

	if err := repo.RemoveDocument(ctx, bob.ID, bio.ID, d2.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob removed from alice's collection: %v", err)
	}
	if err := repo.RemoveDocument(ctx, alice.ID, bio.ID, d2.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.RemoveDocument(ctx, alice.ID, bio.ID, d2.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("second remove: %v", err)
	}

	// Deleting a document removes its links; deleting a collection keeps documents.
	if _, err := docs.DeleteForUser(ctx, alice.ID, d1.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.GetForUser(ctx, alice.ID, bio.ID); got.DocumentCount != 0 {
		t.Errorf("link not cascaded: %d", got.DocumentCount)
	}
	if err := repo.AddDocument(ctx, alice.ID, bio.ID, d2.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteForUser(ctx, bob.ID, bio.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("bob deleted alice's collection: %v", err)
	}
	if err := repo.DeleteForUser(ctx, alice.ID, bio.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := docs.GetForUser(ctx, alice.ID, d2.ID); err != nil {
		t.Errorf("document should survive collection deletion: %v", err)
	}

	// Deleting a user cascades to their documents and collections.
	if _, err := db.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, alice.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM documents WHERE user_id = $1) +
		(SELECT count(*) FROM collections WHERE user_id = $1)`, alice.ID).Scan(&n)
	if n != 0 {
		t.Errorf("%d rows left after user deletion", n)
	}
}
