# StudyMate

StudyMate is an AI study assistant. Students upload their own study materials,
ask questions answered from those materials with citations, and generate
summaries, flashcards and quizzes.

This repository currently contains **Phase 1 (foundation)**, **Phase 2
(document upload and management)**, **Phase 3 (text extraction and
chunking)** and **Phase 4 (AI integration and embeddings)**: accounts and
sessions; uploading, listing, renaming, downloading and deleting study
documents and organizing them into collections; background workers that
extract each document's text and split it into chunks with page and section
metadata; and an OpenAI client with background workers that store a vector
embedding for every chunk in PostgreSQL with pgvector. Search, chat and
study tools come in later phases (see [TODO.md](TODO.md)).

## Stack

- Go (standard library `net/http`, `html/template`, `database/sql`, `log/slog`)
- PostgreSQL (via the `pgx` driver) with the
  [pgvector](https://github.com/pgvector/pgvector) extension
- OpenAI API over plain `net/http` (embeddings and chat completions; no SDK)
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
internal/openai   OpenAI API client: embeddings, chat, retries, typed errors
internal/auth     password hashing, session tokens, CSRF token signing
internal/middleware  sessions, CSRF, security headers, logging, recovery
internal/handlers HTTP handlers and routes
internal/render   template rendering
internal/jobs     background jobs: session cleanup, processing and embedding workers
internal/validation  input validation helpers
migrations        versioned SQL migrations (embedded in the binaries)
web               templates and static assets (embedded)
```

## Requirements

- Go 1.25 or newer
- PostgreSQL 14 or newer, installed and running on your machine
- pgvector 0.8 or newer installed into that PostgreSQL (see [pgvector](#pgvector))
- Optional: an OpenAI API key, for search indexing. Without one the app runs
  normally and documents wait to be indexed.

## Setup

1. Create a database user and database:

   ```sh
   psql -U postgres -c "CREATE ROLE studymate LOGIN PASSWORD 'studymate'"
   psql -U postgres -c "CREATE DATABASE studymate OWNER studymate"
   psql -U postgres -d studymate -c "CREATE EXTENSION IF NOT EXISTS vector"
   ```

   The last command needs a superuser: pgvector is not a "trusted"
   extension, so the `studymate` role cannot create it. Once it exists, the
   migrations (run as `studymate`) use it. If it is missing, the migration
   stops with a message saying what to run.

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
   - Optionally set `OPENAI_API_KEY` and `OPENAI_CHAT_MODEL` to enable search
     indexing (see [Search indexing](#search-indexing-embeddings)). Keep the
     key in `.env` or the environment only; never commit it.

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

## pgvector

StudyMate stores chunk embeddings in a `vector(1536)` column with an HNSW
index, which needs pgvector **0.8 or newer** (0.8 added the iterative index
scans used to filter searches by owner).

**Linux.** Install the package for your PostgreSQL version, for example
`sudo apt install postgresql-17-pgvector` (Debian/Ubuntu with the PGDG
repository) or `sudo dnf install pgvector_17` (RHEL/Fedora with PGDG). Or
build from source:

```sh
git clone --branch v1.0.0 https://github.com/pgvector/pgvector.git   # latest release tag
cd pgvector
make
sudo make install    # uses pg_config to find the PostgreSQL installation
```

**macOS.** `brew install pgvector` (for Homebrew's PostgreSQL), or build from
source as on Linux.

**Windows.** Build with the Microsoft C++ Build Tools (Visual Studio 2019 or
newer with the "Desktop development with C++" workload). Your PostgreSQL
installation must include its development files (`include\server` and
`lib\postgres.lib`; the EDB installer includes them). In an
"x64 Native Tools Command Prompt for VS", run as Administrator if PostgreSQL
is under `C:\Program Files`:

```bat
set "PGROOT=C:\Program Files\PostgreSQL\17"
git clone --branch v1.0.0 https://github.com/pgvector/pgvector.git
cd pgvector
nmake /F Makefile.win
nmake /F Makefile.win install
```

Installing the files needs no server restart. Then, as a superuser, enable
the extension in each database StudyMate uses (including the test
database):

```sh
psql -U postgres -d studymate -c "CREATE EXTENSION IF NOT EXISTS vector"
psql -U postgres -d studymate -c "SELECT extversion FROM pg_extension WHERE extname = 'vector'"
```

Rolling back the embeddings migration leaves the extension installed.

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

OpenAI and search indexing use:

- `OPENAI_API_KEY` (default empty): enables search indexing. Without it the
  server logs a warning, documents are still processed, and the document
  page shows indexing as disabled.
- `OPENAI_BASE_URL` (default `https://api.openai.com/v1`): API root. It must
  be `https`, except for `localhost`, so the key is never sent in clear text.
- `OPENAI_CHAT_MODEL` (required with a key): the chat model for question
  answering in later phases.
- `OPENAI_EMBEDDING_MODEL` (default `text-embedding-3-small`) and
  `OPENAI_EMBEDDING_DIMENSIONS` (default `1536`). The dimension must match
  the database column (1536); the server refuses to start otherwise.
  text-embedding-3 models accept a `dimensions` parameter, so
  `text-embedding-3-large` also works at 1536.
- `OPENAI_TIMEOUT` (default `60s`): time limit for one HTTP request.
- `OPENAI_MAX_RETRIES` (default `3`): retries after rate limits, server
  errors, timeouts and network errors.
- `EMBEDDING_WORKERS` (default `1`), `EMBEDDING_BATCH_SIZE` (default `100`
  chunks per request), `EMBEDDING_POLL_INTERVAL` (default `10s`) and
  `EMBEDDING_MAX_ATTEMPTS` (default `5` worker runs after temporary errors).

`CHUNK_SIZE` is limited to 8000 characters so every chunk fits the embedding
models' input limit. The retrieval and SMTP settings are read and validated,
but nothing uses them yet.

## Search indexing (embeddings)

When a document's chunks are stored, it is queued for search indexing. A
separate pool of background workers (`EMBEDDING_WORKERS`) embeds its chunks
with the OpenAI embeddings API and stores the vectors in
`document_chunks.embedding`. The document page shows the state under
**Search indexing** and refreshes while it runs.

```
none --chunks stored--> pending --claim--> processing --all chunks embedded--> ready
processing --input rejected by the API--> failed --Retry indexing--> pending
processing --temporary error--> pending (until EMBEDDING_MAX_ATTEMPTS, then failed)
processing --bad key, no quota, unknown model--> pending (paused; attempt not counted)
processing --server stopped--> pending (recovered at startup and every 5 minutes)
```

- **Batches and resuming.** Chunks are sent `EMBEDDING_BATCH_SIZE` at a time
  (and split further so a request stays under about 250,000 estimated
  tokens). Each batch is stored as soon as it arrives, so a run that stops
  part-way resumes with the chunks still missing a vector. Every stored batch
  also refreshes the run's timestamp, so long documents are not mistaken for
  abandoned ones.
- **Retries.** The client retries `429`, `5xx`, timeouts and network errors
  with exponential back-off (1 s doubling up to 30 s, half of each delay
  random) and honors `Retry-After` / `retry-after-ms` up to 60 s. Auth
  (`401`/`403`), quota (`insufficient_quota`) and validation (`400`, `404`)
  errors are not retried. When retries run out, the worker puts the document
  back in the queue and backs off.
- **Configuration problems** (bad key, exhausted quota, unknown model) pause
  indexing without using up documents' attempts; it resumes on its own once
  the configuration is fixed and the server restarted.
- **Re-processing** a document replaces its chunks, which removes their
  vectors and queues the document again. A worker still busy with the old
  chunks has its writes rejected.
- **Model changes.** Each document records the model and dimension of its
  vectors. At startup, documents embedded with a different model are queued
  again and their old vectors are cleared before new ones are stored, so
  vectors from different models are never mixed.
- **Token usage.** Every API response's `usage` is recorded in the
  `ai_usage` table per user, document, operation (`embedding` or `chat`) and
  model. Only counts are stored, never text.
- **Privacy in logs.** The API key is only sent in the `Authorization`
  header and is redacted from any error text; request content is never
  logged.
- **Index.** `document_chunks.embedding` has an HNSW index with cosine
  distance. HNSW was chosen over IVFFlat because it can be built on an empty
  table and stays accurate as documents are added, while IVFFlat's clusters
  come from the rows present when the index is built and need rebuilding.
  The repository's `SearchSimilar` query (the basis for semantic search in
  the next phase) filters by owner and model and enables
  `hnsw.iterative_scan` so filtering does not cut results short.
- **Chat.** `service.ChatService` sends chat completions with the configured
  chat model and records their usage. It is not used by any page yet.

## Tests

```sh
go test ./...
```

The repository and migration integration tests need a real PostgreSQL
database with pgvector. The test helper drops every table, function and type
in the `public` schema (but not extensions), so the tests refuse to run
unless the database name contains `test`:

```sh
psql -U postgres -c "CREATE DATABASE studymate_test OWNER studymate"
psql -U postgres -d studymate_test -c "CREATE EXTENSION IF NOT EXISTS vector"
STUDYMATE_TEST_DATABASE_URL="postgres://studymate:studymate@localhost:5432/studymate_test?sslmode=disable" \
  go test -p 1 ./...
```

These tests are skipped when the variable is unset. No test calls the real
OpenAI API: the client is tested against `httptest` servers and the services
against in-memory fakes.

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
