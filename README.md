# StudyMate

StudyMate is an AI study assistant. Students upload their own study materials,
ask questions answered from those materials with citations, and generate
summaries, flashcards and quizzes.

This repository currently contains **Phase 1 (foundation)**, **Phase 2
(document upload and management)** and **Phase 3 (text extraction and
chunking)**: accounts and sessions; uploading, listing, renaming,
downloading and deleting study documents and organizing them into
collections; and background workers that extract each document's text and
split it into chunks with page and section metadata. AI features come in
later phases (see [TODO.md](TODO.md)).

## Stack

- Go (standard library `net/http`, `html/template`, `database/sql`, `log/slog`)
- PostgreSQL (via the `pgx` driver)
- Server-rendered HTML with Bootstrap 5 loaded from a CDN with SRI hashes
- bcrypt password hashing (`golang.org/x/crypto`)
- PDF text extraction with [`github.com/ledongthuc/pdf`](https://github.com/ledongthuc/pdf)
  (pure Go); Unicode normalization with `golang.org/x/text`

## Project layout

```
cmd/server        web server entry point
cmd/migrate       migration command (up | down | status)
internal/config   environment configuration and .env loading
internal/database connection pool, migration runner, schema check
internal/models   domain types
internal/repository  PostgreSQL data access (parameterized queries only)
internal/service  business logic: accounts, sessions, documents, collections
internal/storage  local-disk document storage (random keys, per-user directories)
internal/filetype upload type validation by extension and content
internal/extract  text extraction (PDF, DOCX, TXT, Markdown) and normalization
internal/chunk    deterministic text chunking with page/section metadata
internal/auth     password hashing, session tokens, CSRF token signing
internal/middleware  sessions, CSRF, security headers, logging, recovery
internal/handlers HTTP handlers and routes
internal/render   template rendering
internal/jobs     background jobs: session cleanup, document processing workers
internal/validation  input validation helpers
migrations        versioned SQL migrations (embedded in the binaries)
web               templates and static assets (embedded)
```

## Requirements

- Go 1.25 or newer
- PostgreSQL 14 or newer, installed and running on your machine

## Setup

1. Create a database user and database:

   ```sh
   psql -U postgres -c "CREATE ROLE studymate LOGIN PASSWORD 'studymate'"
   psql -U postgres -c "CREATE DATABASE studymate OWNER studymate"
   ```

2. Create your local configuration:

   ```sh
   cp .env.example .env
   ```

   Edit `.env`:
   - Set `DATABASE_URL`, for example
     `postgres://studymate:studymate@localhost:5432/studymate?sslmode=disable`.
   - Set `SESSION_SECRET` to a random value of at least 32 characters, for
     example the output of `openssl rand -hex 32`. The server refuses the
     placeholder value.

   Real environment variables always take precedence over `.env`.

3. Apply the migrations:

   ```sh
   go run ./cmd/migrate up
   ```

4. Start the server:

   ```sh
   go run ./cmd/server
   ```

   Open http://localhost:8080. The server refuses to start while migrations are
   pending.

## Migrations

```sh
go run ./cmd/migrate status   # list migrations and when they were applied
go run ./cmd/migrate up       # apply all pending migrations
go run ./cmd/migrate down     # roll back the most recent migration
```

Migrations are plain SQL files in `migrations/` named `NNNN_name.up.sql` and
`NNNN_name.down.sql`. Each runs in its own transaction. Applied migrations are
checksummed, so editing one after it has run is reported as an error. A
PostgreSQL advisory lock prevents two migration runs at the same time.

## Configuration

All settings are environment variables. `.env.example` lists every one with
its default value. Only `DATABASE_URL` and `SESSION_SECRET` are required.

Document storage uses:

- `DOCUMENT_STORAGE_PATH` (default `./data/documents`): directory for uploaded
  files. It is created on startup. Back it up together with the database.
- `MAX_UPLOAD_SIZE_MB` (default `25`): per-file upload limit.

Document processing uses:

- `CHUNK_SIZE` (default `1000`) and `CHUNK_OVERLAP` (default `150`): chunk
  length and overlap in characters (Unicode code points).
- `PROCESSING_WORKERS` (default `2`): documents processed at the same time.
- `PROCESSING_POLL_INTERVAL` (default `10s`): how often idle workers check
  the queue. Uploads and retries wake them immediately.
- `PROCESSING_TIMEOUT` (default `2m`): time limit per document.
- `PROCESSING_MAX_ATTEMPTS` (default `3`): attempts after temporary
  (storage or database) errors before a document is marked failed.
- `PROCESSING_MAX_PAGES` (default `2000`) and `PROCESSING_MAX_CHARS`
  (default `5000000`): extraction limits. Text past them is dropped and the
  document shows a notice.

The OpenAI, retrieval and SMTP settings are already read and validated, but
nothing uses them yet. Their features arrive in later phases.

## Tests

```sh
go test ./...
```

The repository and migration integration tests need a real PostgreSQL
database. The test helper drops and recreates the `public` schema, so the
tests refuse to run unless the database name contains `test`:

```sh
psql -U postgres -c "CREATE DATABASE studymate_test OWNER studymate"
STUDYMATE_TEST_DATABASE_URL="postgres://studymate:studymate@localhost:5432/studymate_test?sslmode=disable" \
  go test -p 1 ./...
```

These tests are skipped when the variable is unset.

## Security notes

- Passwords are hashed with bcrypt (cost 12). Passwords over bcrypt's 72-byte
  limit are rejected rather than silently truncated.
- Session tokens are 256-bit random values, and only their SHA-256 hash is
  stored. Session cookies are `HttpOnly` and `SameSite=Lax`, and `Secure` when
  `APP_ENV=production`.
- Login creates a fresh session and discards any existing one. Changing your
  password signs out all other sessions. Expired sessions are rejected and
  cleaned up by a background job.
- Every POST request is protected by a signed double-submit CSRF token: an
  HMAC of a random cookie, keyed from `SESSION_SECRET`. The CSRF cookie rotates
  on login and logout.
- Responses carry a Content-Security-Policy and other security headers.
- Login failures return a generic message, and their timing does not reveal
  whether an account exists.

## Documents and collections

- Supported uploads: PDF, DOCX, TXT and Markdown (`.md`, `.markdown`).
- Each upload starts with the processing status **Waiting for processing**
  (`pending`). The background workers then extract its text (see
  [Document processing](#document-processing)).
- Collections group documents by course or subject. A document can be in
  several collections. Deleting a collection keeps its documents.
- The document list can be filtered by collection and searched by title or
  file name.

### Upload safety

- **Size:** request bodies are capped at the configured limit plus a small
  allowance for the form. Files just over the limit get a message on the form.
  Larger bodies are cut off while reading, and the user sees a
  "File too large" page.
- **Type:** the extension must be one of the supported types, and the content
  must match it. A PDF must start with `%PDF-`. A DOCX must be a ZIP archive
  containing `word/document.xml` and `[Content_Types].xml`. TXT and Markdown
  must be valid UTF-8 with no NUL or other binary control characters. Anything
  else is rejected.
- **Storage paths:** the client's file name is never used on disk. Files are
  stored as `DOCUMENT_STORAGE_PATH/<user id>/<random 128-bit hex>`. Storage
  keys are validated by pattern, in code and by a database constraint, before
  they become a path. The cleaned original file name is kept only for display
  and downloads.
- **Integrity:** uploads are written to a temporary file and renamed into
  place. A SHA-256 checksum is recorded. If saving the metadata fails, the
  file is removed. Deleting a document removes its file.
- **Ownership:** every document and collection query is scoped by user id,
  and another user's records return 404. The `collection_documents` link table
  has foreign keys on `(id, user_id)`, so the database itself cannot link one
  user's document into another user's collection.
- **Downloads** are always sent as `Content-Disposition: attachment` with the
  stored content type, `X-Content-Type-Options: nosniff`, a sandboxing
  Content-Security-Policy and `Cache-Control: private, no-store`.

## Document processing

After an upload, background workers in the server process turn the
document into searchable text chunks:

1. **Claim.** A worker takes the oldest `pending` document and marks it
   `processing`. Claims use `FOR UPDATE SKIP LOCKED`, so workers (and even
   several server processes) never pick the same document.
2. **Verify.** The stored file is read and its size and SHA-256 are checked
   against the values recorded at upload.
3. **Extract** (`internal/extract`):
   - **PDF**: text per page with `github.com/ledongthuc/pdf`, a pure-Go
     reader (no cgo, no external tools). Text is rebuilt from positioned
     glyphs so that word gaps expressed as positioning become spaces. Page
     numbers are kept.
   - **DOCX**: read directly from the ZIP archive with `archive/zip` and
     `encoding/xml`. Paragraphs, line breaks, tabs, tables (one row per line,
     cells separated by `|`) and text boxes are kept; deleted revisions and
     field codes are skipped. Headings (built-in heading styles, recognised
     through `styles.xml` in any Word language, or an outline level) define
     sections. DOCX has no fixed pages, so chunks have no page numbers.
   - **Markdown**: kept as Markdown, with a new section at every heading
     (ATX `#` and setext underlines; headings inside code fences are
     ignored). YAML front matter is skipped.
   - **TXT**: one block; form feeds (`\f`) are treated as page breaks.
4. **Normalize.** Invalid UTF-8, NUL and control characters, zero-width
   characters and soft hyphens are removed; text is put in Unicode NFC form;
   ligatures such as `ﬁ` are expanded; whitespace and blank lines are
   collapsed. NFKC is not used because it would change `x²` into `x2`.
5. **Chunk** (`internal/chunk`). The text is split into chunks of at most
   `CHUNK_SIZE` characters that overlap by up to `CHUNK_OVERLAP`. Chunks end
   at the best boundary in the second half of the window: a page or section
   start, a paragraph break, a sentence end, a line break, then any space.
   Overlap never crosses a section change. The same input always gives the
   same chunks.
6. **Store.** Chunks are saved in `document_chunks` with their position,
   character offsets, first and last page and heading path (for example
   `Cell Biology > Organelles`), and the document becomes `ready`, in one
   transaction.

Open a ready document and choose **View extracted text** to see its chunks.
The document page refreshes by itself while processing runs.

### Failures and retries

| Situation | Result |
| --- | --- |
| Damaged or unreadable file, password-protected PDF, no text (e.g. a scanned PDF), content over the safety limits, file missing or changed on disk, time limit reached | `failed`, with an explanation on the document page |
| Temporary storage or database error | back to `pending` and retried, up to `PROCESSING_MAX_ATTEMPTS`, then `failed` |
| Server stopped during processing | the document goes back to `pending` on shutdown; documents left `processing` by a crash are recovered at startup and every 5 minutes |
| User deletes or retries a document while it is processed | the stale result is discarded |

Failed documents have a **Retry processing** button, which queues them again
with a fresh attempt count.

### Safety limits

Uploaded files are untrusted:

- DOCX parts are size-checked against the archive header **and** while
  decompressing, so a zip bomb fails instead of filling memory. XML entity
  declarations are rejected by Go's XML decoder.
- PDF content streams are decompressed into a byte counter first (32 MB per
  page, 512 MB per document) before they are interpreted. Panics inside the
  PDF parser are recovered.
- Extraction runs in its own goroutine under `PROCESSING_TIMEOUT`, so a
  parser that hangs cannot block a worker.
- Page and character limits bound the text that is stored.
