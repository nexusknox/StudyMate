package testutil

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/storage"
)

type link struct{ collectionID, documentID int64 }

func (m *MemoryStore) init() {
	if m.documents == nil {
		m.documents = map[int64]*models.Document{}
		m.collections = map[int64]*models.Collection{}
		m.links = map[link]bool{}
	}
	if m.chunks == nil {
		m.chunks = map[int64][]models.DocumentChunk{}
	}
	if m.vectors == nil {
		m.vectors = map[int64][]float32{}
	}
}

// Documents returns the document store view.
func (m *MemoryStore) Documents() *MemoryDocuments { return &MemoryDocuments{m: m} }

// Collections returns the collection store view.
func (m *MemoryStore) Collections() *MemoryCollections { return &MemoryCollections{m: m} }

// --- documents ---

type MemoryDocuments struct {
	m *MemoryStore
	// FailCreate makes Create return this error.
	FailCreate error
}

func (s *MemoryDocuments) Create(_ context.Context, d *models.Document, collectionID int64) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	if s.FailCreate != nil {
		return s.FailCreate
	}
	if collectionID > 0 {
		if c, ok := s.m.collections[collectionID]; !ok || c.UserID != d.UserID {
			return models.ErrNotFound
		}
	}
	d.ID = s.m.id()
	d.Status, d.EmbeddingStatus = models.StatusPending, models.EmbeddingNone
	d.CreatedAt = time.Now()
	d.UpdatedAt = d.CreatedAt
	cp := *d
	s.m.documents[d.ID] = &cp
	if collectionID > 0 {
		s.m.links[link{collectionID, d.ID}] = true
	}
	return nil
}

func (s *MemoryDocuments) GetForUser(_ context.Context, userID, id int64) (*models.Document, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	d, ok := s.m.documents[id]
	if !ok || d.UserID != userID {
		return nil, models.ErrNotFound
	}
	cp := *d
	return &cp, nil
}

func (s *MemoryDocuments) ListForUser(_ context.Context, userID int64, f models.DocumentFilter) ([]models.Document, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	var out []models.Document
	q := strings.ToLower(f.Query)
	for _, d := range s.m.documents {
		if d.UserID != userID {
			continue
		}
		if f.CollectionID > 0 && !s.m.links[link{f.CollectionID, d.ID}] {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(d.Title), q) &&
			!strings.Contains(strings.ToLower(d.OriginalFilename), q) {
			continue
		}
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (s *MemoryDocuments) UpdateTitle(_ context.Context, userID, id int64, title string) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	d, ok := s.m.documents[id]
	if !ok || d.UserID != userID {
		return models.ErrNotFound
	}
	d.Title = title
	d.UpdatedAt = time.Now()
	return nil
}

func (s *MemoryDocuments) DeleteForUser(_ context.Context, userID, id int64) (*models.Document, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	d, ok := s.m.documents[id]
	if !ok || d.UserID != userID {
		return nil, models.ErrNotFound
	}
	delete(s.m.documents, id)
	delete(s.m.chunks, id)
	for l := range s.m.links {
		if l.documentID == id {
			delete(s.m.links, l)
		}
	}
	return d, nil
}

// Count returns the number of stored documents.
func (s *MemoryDocuments) Count() int {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	return len(s.m.documents)
}

// --- collections ---

type MemoryCollections struct{ m *MemoryStore }

func (s *MemoryCollections) owned(userID, id int64) (*models.Collection, bool) {
	c, ok := s.m.collections[id]
	return c, ok && c.UserID == userID
}

func (s *MemoryCollections) count(id int64) int {
	n := 0
	for l := range s.m.links {
		if l.collectionID == id {
			n++
		}
	}
	return n
}

func (s *MemoryCollections) nameTaken(userID, exceptID int64, name string) bool {
	for _, c := range s.m.collections {
		if c.UserID == userID && c.ID != exceptID && strings.EqualFold(c.Name, name) {
			return true
		}
	}
	return false
}

func (s *MemoryCollections) Create(_ context.Context, c *models.Collection) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	if s.nameTaken(c.UserID, 0, c.Name) {
		return models.ErrDuplicateCollection
	}
	c.ID = s.m.id()
	c.CreatedAt = time.Now()
	c.UpdatedAt = c.CreatedAt
	cp := *c
	s.m.collections[c.ID] = &cp
	return nil
}

func (s *MemoryCollections) GetForUser(_ context.Context, userID, id int64) (*models.Collection, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	c, ok := s.owned(userID, id)
	if !ok {
		return nil, models.ErrNotFound
	}
	cp := *c
	cp.DocumentCount = s.count(id)
	return &cp, nil
}

func (s *MemoryCollections) sorted(keep func(*models.Collection) bool) []models.Collection {
	var out []models.Collection
	for _, c := range s.m.collections {
		if keep(c) {
			cp := *c
			cp.DocumentCount = s.count(c.ID)
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func (s *MemoryCollections) ListForUser(_ context.Context, userID int64) ([]models.Collection, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	return s.sorted(func(c *models.Collection) bool { return c.UserID == userID }), nil
}

func (s *MemoryCollections) ListForDocument(_ context.Context, userID, documentID int64) ([]models.Collection, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	return s.sorted(func(c *models.Collection) bool {
		return c.UserID == userID && s.m.links[link{c.ID, documentID}]
	}), nil
}

func (s *MemoryCollections) Update(_ context.Context, userID, id int64, name, description string) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	c, ok := s.owned(userID, id)
	if !ok {
		return models.ErrNotFound
	}
	if s.nameTaken(userID, id, name) {
		return models.ErrDuplicateCollection
	}
	c.Name, c.Description, c.UpdatedAt = name, description, time.Now()
	return nil
}

func (s *MemoryCollections) DeleteForUser(_ context.Context, userID, id int64) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	if _, ok := s.owned(userID, id); !ok {
		return models.ErrNotFound
	}
	delete(s.m.collections, id)
	for l := range s.m.links {
		if l.collectionID == id {
			delete(s.m.links, l)
		}
	}
	return nil
}

func (s *MemoryCollections) AddDocument(_ context.Context, userID, collectionID, documentID int64) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	d, ok := s.m.documents[documentID]
	if _, owns := s.owned(userID, collectionID); !owns || !ok || d.UserID != userID {
		return models.ErrNotFound
	}
	s.m.links[link{collectionID, documentID}] = true
	return nil
}

func (s *MemoryCollections) RemoveDocument(_ context.Context, userID, collectionID, documentID int64) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	l := link{collectionID, documentID}
	if _, owns := s.owned(userID, collectionID); !owns || !s.m.links[l] {
		return models.ErrNotFound
	}
	delete(s.m.links, l)
	return nil
}

// --- files ---

// MemoryFiles is an in-memory storage.Store with failure injection.
type MemoryFiles struct {
	mu    sync.Mutex
	files map[string][]byte
	// FailSave and FailDelete make the corresponding calls fail.
	FailSave   error
	FailDelete error
}

var _ storage.Store = (*MemoryFiles)(nil)

func NewMemoryFiles() *MemoryFiles { return &MemoryFiles{files: map[string][]byte{}} }

func (f *MemoryFiles) Save(ctx context.Context, userID int64, r io.Reader) (storage.Object, error) {
	if f.FailSave != nil {
		return storage.Object{}, f.FailSave
	}
	key, err := storage.NewKey(userID)
	if err != nil {
		return storage.Object{}, err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return storage.Object{}, err
	}
	sum := sha256.Sum256(data)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[key] = data
	return storage.Object{Key: key, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}, nil
}

type readSeekNopCloser struct{ *bytes.Reader }

func (readSeekNopCloser) Close() error { return nil }

func (f *MemoryFiles) Open(_ context.Context, key string) (storage.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return readSeekNopCloser{bytes.NewReader(data)}, nil
}

func (f *MemoryFiles) Delete(_ context.Context, key string) error {
	if f.FailDelete != nil {
		return f.FailDelete
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, key)
	return nil
}

// Get returns the stored bytes for key.
func (f *MemoryFiles) Get(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[key]
	return data, ok
}

// Put replaces the stored bytes for key (e.g. to simulate corruption).
func (f *MemoryFiles) Put(key string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[key] = data
}

// Count returns the number of stored files.
func (f *MemoryFiles) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.files)
}

// ErrInjected is a generic failure for tests.
var ErrInjected = errors.New("injected failure")
