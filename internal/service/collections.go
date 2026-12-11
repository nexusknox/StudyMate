package service

import (
	"context"
	"errors"
	"strings"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/validation"
)

// CollectionStore is the collection persistence the services need. Every
// method is scoped to one user.
type CollectionStore interface {
	Create(ctx context.Context, c *models.Collection) error
	GetForUser(ctx context.Context, userID, id int64) (*models.Collection, error)
	ListForUser(ctx context.Context, userID int64) ([]models.Collection, error)
	ListForDocument(ctx context.Context, userID, documentID int64) ([]models.Collection, error)
	Update(ctx context.Context, userID, id int64, name, description string) error
	DeleteForUser(ctx context.Context, userID, id int64) error
	AddDocument(ctx context.Context, userID, collectionID, documentID int64) error
	RemoveDocument(ctx context.Context, userID, collectionID, documentID int64) error
}

// Collection field limits.
const (
	MaxCollectionName        = 100
	MaxCollectionDescription = 500
)

// CollectionService organizes documents into collections such as courses
// or subjects.
type CollectionService struct {
	collections CollectionStore
}

func NewCollectionService(collections CollectionStore) *CollectionService {
	return &CollectionService{collections: collections}
}

// CollectionInput is the create/edit collection form.
type CollectionInput struct {
	Name        string
	Description string
}

func (in *CollectionInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	v := validation.New()
	v.Check(validation.LengthBetween(in.Name, 1, MaxCollectionName), "name",
		"Enter a name (up to 100 characters).")
	v.Check(validation.LengthBetween(in.Description, 0, MaxCollectionDescription), "description",
		"Description must be at most 500 characters.")
	if !v.Valid() {
		return &ValidationError{Fields: v.Errors}
	}
	return nil
}

func errDuplicateName() error {
	return fieldError("name", "You already have a collection with this name.")
}

// Create adds a collection for the user.
func (s *CollectionService) Create(ctx context.Context, userID int64, in CollectionInput) (*models.Collection, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	c := &models.Collection{UserID: userID, Name: in.Name, Description: in.Description}
	err := s.collections.Create(ctx, c)
	if errors.Is(err, models.ErrDuplicateCollection) {
		return nil, errDuplicateName()
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Update renames the collection or changes its description.
func (s *CollectionService) Update(ctx context.Context, userID, id int64, in CollectionInput) error {
	if err := in.validate(); err != nil {
		return err
	}
	err := s.collections.Update(ctx, userID, id, in.Name, in.Description)
	if errors.Is(err, models.ErrDuplicateCollection) {
		return errDuplicateName()
	}
	return err
}

// Get returns the user's collection or models.ErrNotFound.
func (s *CollectionService) Get(ctx context.Context, userID, id int64) (*models.Collection, error) {
	return s.collections.GetForUser(ctx, userID, id)
}

// List returns the user's collections sorted by name.
func (s *CollectionService) List(ctx context.Context, userID int64) ([]models.Collection, error) {
	return s.collections.ListForUser(ctx, userID)
}

// ForDocument returns the user's collections containing the document.
func (s *CollectionService) ForDocument(ctx context.Context, userID, documentID int64) ([]models.Collection, error) {
	return s.collections.ListForDocument(ctx, userID, documentID)
}

// Delete removes the collection; its documents are kept.
func (s *CollectionService) Delete(ctx context.Context, userID, id int64) error {
	return s.collections.DeleteForUser(ctx, userID, id)
}

// AddDocument files the document into the collection. Both must belong to
// the user, otherwise models.ErrNotFound is returned.
func (s *CollectionService) AddDocument(ctx context.Context, userID, collectionID, documentID int64) error {
	return s.collections.AddDocument(ctx, userID, collectionID, documentID)
}

// RemoveDocument takes the document out of the collection.
func (s *CollectionService) RemoveDocument(ctx context.Context, userID, collectionID, documentID int64) error {
	return s.collections.RemoveDocument(ctx, userID, collectionID, documentID)
}
