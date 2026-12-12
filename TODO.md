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

## Phase 3: Extraction and chunking (done)

- [x] PDF text extraction per page (pure Go, layout-aware word spacing, PDF 2.0 headers)
- [x] DOCX text extraction (paragraphs, tables, text boxes, heading sections) with zip bomb limits
- [x] TXT (form feeds as page breaks) and Markdown (heading sections, code fences, front matter)
- [x] Page number preservation where the format has pages
- [x] Text normalization (UTF-8 cleanup, NFC, ligatures, whitespace)
- [x] Deterministic chunking by characters (`CHUNK_SIZE`, `CHUNK_OVERLAP`) preferring page, section, paragraph and sentence boundaries
- [x] `document_chunks` table with index, offsets, page range and heading path
- [x] Background workers (`PROCESSING_WORKERS`) woken by uploads, with `SKIP LOCKED` claims
- [x] Error handling: permanent failures with user-facing messages, transient retries, time limit, stale run recovery
- [x] Retry button for failed documents; extracted text view; live status updates on the document page
- [x] Extractor, chunker, state machine, repository integration, render and end-to-end handler tests

## Phase 4: AI integration and embeddings (waiting for approval)

- [ ] OpenAI client, embedding generation and pgvector storage for `document_chunks`
- [ ] Background embedding workers with retry and API error handling
- [ ] Token usage tracking

## Later phases

- [ ] Semantic, keyword and hybrid search over chunks
- [ ] Document tags
- [ ] Chat with citations (chunk pages and sections are already stored)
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
- Scanned PDFs (images without a text layer) fail with "No text was found":
  there is no OCR.
- PDF text order follows the PDF's content stream. Most documents read
  correctly, but some multi-column or heavily designed layouts may interleave
  text, and words hyphenated across lines stay hyphenated.
- PDFs whose fonts lack width tables fall back to simpler extraction that
  may join words positioned without spaces.
- Password-protected PDFs (with a user password) cannot be processed.
- DOCX headers, footers, footnotes, comments and embedded images are not
  extracted, and DOCX chunks have no page numbers (Word pages depend on
  rendering).
- Chunk sizes are in characters, not model tokens; Phase 4 can budget tokens
  on top.
- A parser that hangs is abandoned after `PROCESSING_TIMEOUT`, but Go cannot
  stop its goroutine; it keeps using CPU until it finishes. Each such
  document is processed only once per retry.
- Workers run inside the web server process; there is no separate worker
  command yet.
- Keyword (full-text) search over chunks is not built yet (Phase 5).
