package models

import (
	"errors"
	"time"
)

// DocumentStatus tracks where a document is in the processing pipeline.
type DocumentStatus string

// Document statuses. Uploads start as pending; text extraction (Phase 3)
// moves them to processing and then ready or failed.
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
	StatusMessage    string
	ProcessedAt      *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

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
