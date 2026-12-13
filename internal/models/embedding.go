package models

import "time"

// EmbeddingStatus tracks a document's chunk embeddings.
type EmbeddingStatus string

// Embedding statuses. A document is 'none' until text extraction has
// produced chunks; it then waits as pending until a worker embeds all of
// its chunks (processing) and becomes ready, or failed after permanent
// errors or too many temporary ones.
const (
	EmbeddingNone       EmbeddingStatus = "none"
	EmbeddingPending    EmbeddingStatus = "pending"
	EmbeddingProcessing EmbeddingStatus = "processing"
	EmbeddingReady      EmbeddingStatus = "ready"
	EmbeddingFailed     EmbeddingStatus = "failed"
)

// Label is a short human-readable description of the status.
func (s EmbeddingStatus) Label() string {
	switch s {
	case EmbeddingNone:
		return "Not started"
	case EmbeddingPending:
		return "Waiting"
	case EmbeddingProcessing:
		return "Indexing"
	case EmbeddingReady:
		return "Ready"
	case EmbeddingFailed:
		return "Failed"
	}
	return string(s)
}

// ChunkText is a chunk waiting for its embedding.
type ChunkText struct {
	ID      int64
	Content string
}

// ChunkEmbedding is the vector computed for a chunk.
type ChunkEmbedding struct {
	ChunkID int64
	Vector  []float32
}

// ChunkMatch is a chunk found by a similarity search.
type ChunkMatch struct {
	Chunk         DocumentChunk
	DocumentTitle string
	// Distance is the cosine distance to the query (0 = same direction,
	// 2 = opposite).
	Distance float64
}

// AI operations recorded in the usage log.
const (
	OperationEmbedding = "embedding"
	OperationChat      = "chat"
)

// AIUsage is one entry of the token usage log.
type AIUsage struct {
	UserID int64
	// DocumentID is 0 when the request was not about a document.
	DocumentID       int64
	Operation        string
	Model            string
	Requests         int
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	CreatedAt        time.Time
}

// UsageTotal sums the usage log for one operation and model.
type UsageTotal struct {
	Operation        string
	Model            string
	Requests         int64
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
}
