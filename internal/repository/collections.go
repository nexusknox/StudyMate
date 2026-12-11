package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/nexusknox/studymate/internal/models"
)

// CollectionRepository persists collections and their document links. All
// queries are scoped by user_id.
type CollectionRepository struct {
	db DBTX
}

func NewCollectionRepository(db DBTX) *CollectionRepository {
	return &CollectionRepository{db: db}
}

const collectionColumns = `c.id, c.user_id, c.name, c.description, c.created_at, c.updated_at`

func scanCollection(row scanner, extra ...any) (*models.Collection, error) {
	var c models.Collection
	dest := append([]any{&c.ID, &c.UserID, &c.Name, &c.Description, &c.CreatedAt, &c.UpdatedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	return &c, nil
}

// Create inserts c and fills in its ID and timestamps. It returns
// models.ErrDuplicateCollection if the user already has a collection with
// that name.
func (r *CollectionRepository) Create(ctx context.Context, c *models.Collection) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO collections (user_id, name, description) VALUES ($1, $2, $3)
		RETURNING id, created_at, updated_at`, c.UserID, c.Name, c.Description,
	).Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt)
	if uniqueViolation(err) == "collections_user_name_key" {
		return models.ErrDuplicateCollection
	}
	if err != nil {
		return fmt.Errorf("insert collection: %w", err)
	}
	return nil
}

// GetForUser returns the user's collection with its document count.
func (r *CollectionRepository) GetForUser(ctx context.Context, userID, id int64) (*models.Collection, error) {
	var count int
	c, err := scanCollection(r.db.QueryRowContext(ctx, `
		SELECT `+collectionColumns+`,
		       (SELECT count(*) FROM collection_documents cd WHERE cd.collection_id = c.id)
		FROM collections c WHERE c.id = $1 AND c.user_id = $2`, id, userID), &count)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("select collection: %w", err)
	}
	c.DocumentCount = count
	return c, nil
}

// ListForUser returns the user's collections sorted by name, with document
// counts.
func (r *CollectionRepository) ListForUser(ctx context.Context, userID int64) ([]models.Collection, error) {
	return r.list(ctx, `
		SELECT `+collectionColumns+`, count(cd.document_id)
		FROM collections c
		LEFT JOIN collection_documents cd ON cd.collection_id = c.id
		WHERE c.user_id = $1
		GROUP BY c.id
		ORDER BY lower(c.name), c.id`, userID)
}

// ListForDocument returns the user's collections that contain the document.
func (r *CollectionRepository) ListForDocument(ctx context.Context, userID, documentID int64) ([]models.Collection, error) {
	return r.list(ctx, `
		SELECT `+collectionColumns+`, 0
		FROM collections c
		JOIN collection_documents cd ON cd.collection_id = c.id
		WHERE c.user_id = $1 AND cd.document_id = $2
		ORDER BY lower(c.name), c.id`, userID, documentID)
}

func (r *CollectionRepository) list(ctx context.Context, query string, args ...any) ([]models.Collection, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list collections: %w", err)
	}
	defer rows.Close()
	var out []models.Collection
	for rows.Next() {
		var count int
		c, err := scanCollection(rows, &count)
		if err != nil {
			return nil, fmt.Errorf("scan collection: %w", err)
		}
		c.DocumentCount = count
		out = append(out, *c)
	}
	return out, rows.Err()
}

// Update changes the name and description of the user's collection.
func (r *CollectionRepository) Update(ctx context.Context, userID, id int64, name, description string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE collections SET name = $3, description = $4 WHERE id = $1 AND user_id = $2`,
		id, userID, name, description)
	if uniqueViolation(err) == "collections_user_name_key" {
		return models.ErrDuplicateCollection
	}
	if err != nil {
		return fmt.Errorf("update collection: %w", err)
	}
	return expectOne(res)
}

// DeleteForUser removes the user's collection. Its documents are kept.
func (r *CollectionRepository) DeleteForUser(ctx context.Context, userID, id int64) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM collections WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return fmt.Errorf("delete collection: %w", err)
	}
	return expectOne(res)
}

// AddDocument puts the document into the collection. Both must belong to
// userID, otherwise models.ErrNotFound is returned. Adding a document that
// is already in the collection is not an error.
func (r *CollectionRepository) AddDocument(ctx context.Context, userID, collectionID, documentID int64) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO collection_documents (collection_id, document_id, user_id)
		VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, collectionID, documentID, userID)
	if foreignKeyViolation(err) {
		return models.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("add document to collection: %w", err)
	}
	return nil
}

// RemoveDocument takes the document out of the collection.
func (r *CollectionRepository) RemoveDocument(ctx context.Context, userID, collectionID, documentID int64) error {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM collection_documents
		WHERE collection_id = $1 AND document_id = $2 AND user_id = $3`, collectionID, documentID, userID)
	if err != nil {
		return fmt.Errorf("remove document from collection: %w", err)
	}
	return expectOne(res)
}
