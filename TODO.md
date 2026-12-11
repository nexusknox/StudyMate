# TODO

## Phase 1: Foundation (done)

- [x] Go project structure, `cmd/server` and `cmd/migrate` entry points
- [x] Environment configuration with validation and `.env` support
- [x] PostgreSQL connection pool and versioned migration runner
- [x] Users and sessions schema
- [x] Registration, login and logout with secure server-side sessions
- [x] CSRF protection on all state-changing requests
- [x] Input validation
- [x] Responsive layout: landing, register, login, dashboard, settings, error pages
- [x] Settings: display name and password change
- [x] Expired session cleanup job
- [x] Unit, handler and PostgreSQL integration tests

## Phase 2: Document management (done)

- [x] Documents, collections and collection_documents schema
- [x] Upload PDF, DOCX, TXT and Markdown with a configurable size limit
- [x] File validation by extension and content (magic bytes, DOCX structure, UTF-8 text)
- [x] Local filesystem storage with random keys, per-user directories and SHA-256 checksums
- [x] Document list with collection filter and title search, detail page, download, rename and delete
- [x] Collections: create, edit, delete, add and remove documents, upload into a collection
- [x] Processing status field (new uploads are `pending`)
- [x] Owner-only access everywhere (other users get 404)
- [x] Repository integration, service, storage, validation and end-to-end handler tests

## Phase 3: Extraction and chunking (waiting for approval)

- [ ] PDF, DOCX, TXT and Markdown text extraction and chunking (`CHUNK_SIZE`, `CHUNK_OVERLAP`)
- [ ] Workers that pick up `pending` documents and update their status
- [ ] Retry for `failed` documents

## Later phases

- [ ] Full-text search inside documents
- [ ] Document tags
- [ ] Embeddings and vector retrieval (`OPENAI_*`, `RETRIEVAL_TOP_K`)
- [ ] Chat with citations
- [ ] Summaries, flashcards and quizzes
- [ ] Progress tracking and weak-topic insights
- [ ] Email (password reset, notifications) via SMTP

## Known limitations

- No password reset yet: it needs the email support from a later phase.
- No rate limiting on login and registration yet.
- No email verification.
- Deleting a user account (not exposed in the UI yet) removes their database
  rows by cascade but not their files on disk.
- Temporary `.upload-*` files left by a crash during an upload are not cleaned
  up automatically.
- Uploads are buffered in memory up to 4 MB per request; larger parts spill to
  the OS temp directory and are removed when the request ends.
