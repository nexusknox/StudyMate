package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/nexusknox/studymate/internal/models"
)

// RetryDocument queues a document whose processing failed for another try.
func (h *Handlers) RetryDocument(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	err := h.Docs.Retry(r.Context(), currentUserID(r), id)
	switch {
	case err == nil:
		h.flash.set(w, "document_retry")
	case errors.Is(err, models.ErrInvalidState):
		h.flash.set(w, "document_retry_unavailable")
	default:
		h.notFoundOrError(w, r, err)
		return
	}
	http.Redirect(w, r, "/documents/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// RetryIndexing queues a document whose search indexing (embeddings)
// failed for another try.
func (h *Handlers) RetryIndexing(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok || h.Indexing == nil {
		h.NotFound(w, r)
		return
	}
	err := h.Indexing.Retry(r.Context(), currentUserID(r), id)
	switch {
	case err == nil:
		h.flash.set(w, "index_retry")
	case errors.Is(err, models.ErrInvalidState):
		h.flash.set(w, "index_retry_unavailable")
	default:
		h.notFoundOrError(w, r, err)
		return
	}
	http.Redirect(w, r, "/documents/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// DocumentText shows the document's extracted text, chunk by chunk.
func (h *Handlers) DocumentText(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	tp, err := h.Docs.Text(r.Context(), currentUserID(r), id, page)
	if err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	p := h.page(w, r, tp.Document.Title+" \u00B7 Extracted text", "documents")
	p.Data = map[string]any{
		"Document": tp.Document,
		"Chunks":   tp.Chunks,
		"Page":     tp.Page,
		"Pages":    tp.Pages,
		"Prev":     tp.Page - 1,
		"Next":     nextPage(tp.Page, tp.Pages),
	}
	h.Renderer.Render(w, http.StatusOK, "document_text", p)
}

func nextPage(page, pages int) int {
	if page < pages {
		return page + 1
	}
	return 0
}

// documentStatus is the JSON returned by DocumentStatus.
type documentStatus struct {
	Status  models.DocumentStatus `json:"status"`
	Label   string                `json:"label"`
	Message string                `json:"message"`
	Chunks  int                   `json:"chunks"`
	// Search indexing (embeddings) state.
	IndexStatus  models.EmbeddingStatus `json:"index_status"`
	IndexLabel   string                 `json:"index_label"`
	IndexMessage string                 `json:"index_message"`
	IndexEnabled bool                   `json:"index_enabled"`
}

// DocumentStatus reports a document's processing status as JSON, for the
// detail page to poll while processing runs.
func (h *Handlers) DocumentStatus(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		http.NotFound(w, r)
		return
	}
	doc, err := h.Docs.Get(r.Context(), currentUserID(r), id)
	if errors.Is(err, models.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.Logger.ErrorContext(r.Context(), "document status", "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(documentStatus{Status: doc.Status, Label: doc.Status.Label(),
		Message: doc.StatusMessage, Chunks: doc.ChunkCount, IndexStatus: doc.EmbeddingStatus,
		IndexLabel: doc.EmbeddingStatus.Label(), IndexMessage: doc.EmbeddingMessage, IndexEnabled: h.indexingEnabled()})
}
