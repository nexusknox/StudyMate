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

## Phase 2: Document management (waiting for approval)

- [ ] Courses / subjects to organize materials
- [ ] Upload PDF, DOCX, TXT and Markdown files (size limit, type sniffing, safe storage paths)
- [ ] Document list, detail, rename and delete (owner-only access)
- [ ] Background processing status

## Later phases

- [ ] Text extraction and chunking (`CHUNK_SIZE`, `CHUNK_OVERLAP`)
- [ ] Embeddings and vector retrieval (`OPENAI_*`, `RETRIEVAL_TOP_K`)
- [ ] Chat with citations
- [ ] Summaries, flashcards and quizzes
- [ ] Progress tracking and weak-topic insights
- [ ] Email (password reset, notifications) via SMTP

## Known limitations

- No password reset yet: it needs the email support from a later phase.
- No rate limiting on login and registration yet.
- No email verification.
