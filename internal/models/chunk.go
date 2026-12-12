package models

import "time"

// DocumentChunk is a piece of a document's extracted text, the unit that
// retrieval works with.
type DocumentChunk struct {
	ID         int64
	DocumentID int64
	UserID     int64
	// Index is the 0-based position of the chunk in the document.
	Index   int
	Content string
	// CharStart and CharEnd are code point offsets in the normalized text.
	CharStart int
	CharEnd   int
	// PageStart and PageEnd are 0 when the format has no pages.
	PageStart int
	PageEnd   int
	// Section is the heading path the chunk starts in, or "".
	Section   string
	CreatedAt time.Time
}

// ProcessingResult is the outcome of extracting and chunking a document.
type ProcessingResult struct {
	PageCount int
	CharCount int
	Chunks    []DocumentChunk
	// Notice is shown with the ready document, e.g. when text was truncated.
	Notice string
}
