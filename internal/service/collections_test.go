package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/service"
)

func TestCollectionLifecycle(t *testing.T) {
	f := newDocFixture()
	svc := f.collections
	ctx := context.Background()

	_, err := svc.Create(ctx, 1, service.CollectionInput{Name: "  "})
	fieldErr(t, err, "name")
	_, err = svc.Create(ctx, 1, service.CollectionInput{Name: "x", Description: strings.Repeat("d", 501)})
	fieldErr(t, err, "description")

	c, err := svc.Create(ctx, 1, service.CollectionInput{Name: " Chemistry ", Description: " CHEM 201 "})
	if err != nil || c.Name != "Chemistry" || c.Description != "CHEM 201" {
		t.Fatalf("create: %+v %v", c, err)
	}
	_, err = svc.Create(ctx, 1, service.CollectionInput{Name: "chemistry"})
	if msg := fieldErr(t, err, "name"); !strings.Contains(msg, "already have") {
		t.Errorf("duplicate message %q", msg)
	}
	if _, err := svc.Create(ctx, 2, service.CollectionInput{Name: "Chemistry"}); err != nil {
		t.Errorf("other users may reuse the name: %v", err)
	}

	other, _ := svc.Create(ctx, 1, service.CollectionInput{Name: "Maths"})
	fieldErr(t, svc.Update(ctx, 1, other.ID, service.CollectionInput{Name: "CHEMISTRY"}), "name")
	if err := svc.Update(ctx, 2, other.ID, service.CollectionInput{Name: "Mine"}); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("foreign update: %v", err)
	}
	if err := svc.Update(ctx, 1, other.ID, service.CollectionInput{Name: "Calculus"}); err != nil {
		t.Fatal(err)
	}

	d, _ := f.svc.Upload(ctx, 1, upload("a.txt", []byte("a")))
	if err := svc.AddDocument(ctx, 2, c.ID, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("foreign add: %v", err)
	}
	if err := svc.AddDocument(ctx, 1, c.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(ctx, 1, c.ID); got.DocumentCount != 1 {
		t.Errorf("count = %d", got.DocumentCount)
	}
	if list, _ := svc.List(ctx, 1); len(list) != 2 || list[0].Name != "Calculus" {
		t.Errorf("list: %+v", list)
	}
	if err := svc.RemoveDocument(ctx, 1, c.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, 2, c.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("foreign delete: %v", err)
	}
	if err := svc.Delete(ctx, 1, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(ctx, 1, c.ID); !errors.Is(err, models.ErrNotFound) {
		t.Error("collection not deleted")
	}
	if _, err := f.svc.Get(ctx, 1, d.ID); err != nil {
		t.Error("document must survive collection deletion")
	}
}
