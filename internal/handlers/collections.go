package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/service"
)

// CollectionService is the collection behaviour the handlers need.
type CollectionService interface {
	Create(ctx context.Context, userID int64, in service.CollectionInput) (*models.Collection, error)
	Update(ctx context.Context, userID, id int64, in service.CollectionInput) error
	Get(ctx context.Context, userID, id int64) (*models.Collection, error)
	List(ctx context.Context, userID int64) ([]models.Collection, error)
	ForDocument(ctx context.Context, userID, documentID int64) ([]models.Collection, error)
	Delete(ctx context.Context, userID, id int64) error
	AddDocument(ctx context.Context, userID, collectionID, documentID int64) error
	RemoveDocument(ctx context.Context, userID, collectionID, documentID int64) error
}

func collectionForm(r *http.Request) service.CollectionInput {
	return service.CollectionInput{Name: r.PostForm.Get("name"), Description: r.PostForm.Get("description")}
}

func (h *Handlers) renderCollections(w http.ResponseWriter, r *http.Request, status int, form map[string]string, errs map[string]string) {
	list, err := h.Collections.List(r.Context(), currentUserID(r))
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	p := h.page(w, r, "Collections", "collections")
	p.Form = form
	p.Errors = errs
	p.Data = map[string]any{"Collections": list}
	h.Renderer.Render(w, status, "collections", p)
}

// ListCollections shows the user's collections and the create form.
func (h *Handlers) ListCollections(w http.ResponseWriter, r *http.Request) {
	h.renderCollections(w, r, http.StatusOK, nil, nil)
}

// CreateCollection handles the new-collection form.
func (h *Handlers) CreateCollection(w http.ResponseWriter, r *http.Request) {
	if err := parseForm(w, r); err != nil {
		h.badRequest(w, r)
		return
	}
	in := collectionForm(r)
	c, err := h.Collections.Create(r.Context(), currentUserID(r), in)
	var ve *service.ValidationError
	if errors.As(err, &ve) {
		h.renderCollections(w, r, http.StatusUnprocessableEntity,
			map[string]string{"name": in.Name, "description": in.Description}, ve.Fields)
		return
	}
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	h.flash.set(w, "collection_created")
	http.Redirect(w, r, "/collections/"+strconv.FormatInt(c.ID, 10), http.StatusSeeOther)
}

func (h *Handlers) renderCollection(w http.ResponseWriter, r *http.Request, status int, c *models.Collection,
	form map[string]string, errs map[string]string) {
	docs, err := h.Docs.List(r.Context(), currentUserID(r), models.DocumentFilter{CollectionID: c.ID})
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	p := h.page(w, r, c.Name, "collections")
	if form == nil {
		form = map[string]string{"name": c.Name, "description": c.Description}
	}
	p.Form = form
	p.Errors = errs
	p.Data = map[string]any{"Collection": c, "Documents": docs}
	h.Renderer.Render(w, status, "collection", p)
}

// ShowCollection lists the documents in one of the user's collections.
func (h *Handlers) ShowCollection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	c, err := h.Collections.Get(r.Context(), currentUserID(r), id)
	if err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	h.renderCollection(w, r, http.StatusOK, c, nil, nil)
}

// UpdateCollection handles the edit-collection form.
func (h *Handlers) UpdateCollection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	if err := parseForm(w, r); err != nil {
		h.badRequest(w, r)
		return
	}
	userID := currentUserID(r)
	in := collectionForm(r)
	err := h.Collections.Update(r.Context(), userID, id, in)
	var ve *service.ValidationError
	if errors.As(err, &ve) {
		c, gerr := h.Collections.Get(r.Context(), userID, id)
		if gerr != nil {
			h.notFoundOrError(w, r, gerr)
			return
		}
		h.renderCollection(w, r, http.StatusUnprocessableEntity, c,
			map[string]string{"name": in.Name, "description": in.Description}, ve.Fields)
		return
	}
	if err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	h.flash.set(w, "collection_updated")
	http.Redirect(w, r, "/collections/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// DeleteCollection removes a collection; its documents are kept.
func (h *Handlers) DeleteCollection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	if err := h.Collections.Delete(r.Context(), currentUserID(r), id); err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	h.flash.set(w, "collection_deleted")
	http.Redirect(w, r, "/collections", http.StatusSeeOther)
}
