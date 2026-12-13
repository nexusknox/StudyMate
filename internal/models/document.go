package models

import (
	"errors"
	"time"
)

// DocumentStatus tracks where a document is in the processing pipeline.
type DocumentStatus string

// Document statuses. Uploads start as pending; a background worker moves
// them to processing and then ready or failed. Failed documents can be
// retried, which makes them pending again.
const (
	StatusPending    DocumentStatus = "pending"
	StatusProcessing DocumentStatus = "processing"
	StatusReady      DocumentStatus = "ready"
	StatusFailed     DocumentStatus = "failed"
)

// Label is a short human-readable description of the status.
func (s DocumentStatus) Label() string {
	switch s {
	case StatusPending:
		return "Waiting for processing"
	case StatusProcessing:
		return "Processing"
	case StatusReady:
		return "Ready"
	case StatusFailed:
		return "Processing failed"
	}
	return string(s)
}

// Document is an uploaded study file. The file itself is stored on disk
// under StorageKey; OriginalFilename is display metadata only.
type Document struct {
	ID               int64
	UserID           int64
	Title            string
	OriginalFilename string
	StorageKey       string
	FileType         string // pdf | docx | txt | md
	ContentType      string
	SizeBytes        int64
	ChecksumSHA256   string // lower-case hex
	Status           DocumentStatus
	// StatusMessage explains a failure, or notes something about a ready
	// document (for example that its text was truncated).
	StatusMessage string
	ProcessedAt   *time.Time
	// ProcessingAttempts counts worker runs since the upload or the last
	// manual retry.
	ProcessingAttempts  int
	ProcessingStartedAt *time.Time
	// PageCount is 0 for formats without pages.
	PageCount  int
	CharCount  int
	ChunkCount int
	// Embedding state of the document's chunks; see EmbeddingStatus.
	EmbeddingStatus EmbeddingStatus
	// EmbeddingMessage explains a failure or a delay to the owner.
	EmbeddingMessage   string
	EmbeddingAttempts  int
	EmbeddingStartedAt *time.Time
	// EmbeddingModel and EmbeddingDimensions describe the stored vectors
	// ("" and 0 before the first batch is stored).
	EmbeddingModel      string
	EmbeddingDimensions int
	EmbeddedAt          *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// ErrInvalidState is returned when an action does not apply to a document
// in its current processing state, such as retrying one that has not failed.
var ErrInvalidState = errors.New("action not allowed in the document's current state")

// Collection groups a user's documents, e.g. by course or subject.
type Collection struct {
	ID          int64
	UserID      int64
	Name        string
	Description string
	// DocumentCount is filled in by list queries.
	DocumentCount int
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// ErrDuplicateCollection is returned when a user already has a collection
// with the same name (case-insensitive).
var ErrDuplicateCollection = errors.New("collection name already used")

// DocumentFilter narrows a document listing. Zero values mean "no filter".
type DocumentFilter struct {
	CollectionID int64
	// Query matches titles and original file names, case-insensitively.
	Query string
	Limit int
}
