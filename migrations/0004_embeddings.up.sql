-- Phase 4: chunk embeddings stored with pgvector, and AI token usage.

-- ---------------------------------------------------------------------------
-- pgvector
-- CREATE EXTENSION needs a superuser (pgvector is not a trusted extension).
-- When the application role cannot create it, a superuser runs
-- `CREATE EXTENSION vector;` in this database once; after that this
-- migration (and re-running it) works for the normal role.
-- ---------------------------------------------------------------------------
DO $$
DECLARE
    v TEXT;
BEGIN
    SELECT extversion INTO v FROM pg_extension WHERE extname = 'vector';
    IF v IS NULL THEN
        IF NOT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = 'vector') THEN
            RAISE EXCEPTION 'the pgvector extension is not installed on this PostgreSQL server; install pgvector 0.8 or newer (see README)'
                USING HINT = 'Install pgvector 0.8 or newer (see the README section "pgvector"), then run the migrations again.';
        END IF;
        BEGIN
            CREATE EXTENSION vector;
        EXCEPTION WHEN insufficient_privilege THEN
            RAISE EXCEPTION 'permission denied to create the pgvector extension; as a superuser run CREATE EXTENSION vector; in this database, then migrate again'
                USING HINT = 'Connect to this database as a superuser and run: CREATE EXTENSION vector; then run the migrations again.';
        END;
        SELECT extversion INTO v FROM pg_extension WHERE extname = 'vector';
    END IF;
    -- 0.8 added iterative index scans, used to filter nearest-neighbour
    -- searches by owner without losing results.
    IF string_to_array(split_part(v, '-', 1), '.')::INT[] < ARRAY[0, 8, 0] THEN
        RAISE EXCEPTION 'pgvector % is too old; 0.8.0 or newer is required', v
            USING HINT = 'Install a newer pgvector, then run: ALTER EXTENSION vector UPDATE;';
    END IF;
END
$$;

-- ---------------------------------------------------------------------------
-- documents: embedding state
-- 'none' until text extraction has produced chunks, then
-- pending -> processing -> ready | failed. The model and dimensions used
-- are recorded so a configuration change can be detected and the
-- document re-embedded.
-- ---------------------------------------------------------------------------
ALTER TABLE documents
    ADD COLUMN embedding_status     TEXT        NOT NULL DEFAULT 'none',
    ADD COLUMN embedding_message    TEXT        NOT NULL DEFAULT '',
    -- Worker runs since the chunks were created or the last manual retry.
    ADD COLUMN embedding_attempts   INT         NOT NULL DEFAULT 0,
    -- Start of the current run, refreshed after every stored batch so
    -- long documents are not mistaken for abandoned ones.
    ADD COLUMN embedding_started_at TIMESTAMPTZ,
    ADD COLUMN embedding_model      TEXT        NOT NULL DEFAULT '',
    ADD COLUMN embedding_dimensions INT,
    ADD COLUMN embedded_at          TIMESTAMPTZ,
    ADD CONSTRAINT documents_embedding_status_check
        CHECK (embedding_status IN ('none', 'pending', 'processing', 'ready', 'failed')),
    ADD CONSTRAINT documents_embedding_attempts_check CHECK (embedding_attempts >= 0),
    ADD CONSTRAINT documents_embedding_dimensions_check
        CHECK (embedding_dimensions IS NULL OR embedding_dimensions > 0);

-- Documents processed before this migration get embedded too.
UPDATE documents SET embedding_status = 'pending' WHERE status = 'ready';

-- Small partial index for the embedding queue.
CREATE INDEX documents_embedding_queue_idx ON documents (processed_at, id)
    WHERE embedding_status IN ('pending', 'processing');

-- ---------------------------------------------------------------------------
-- document_chunks: the embedding vector
-- The dimension is fixed by the column type and must match
-- OPENAI_EMBEDDING_DIMENSIONS (the server checks at startup). NULL means
-- not embedded yet.
--
-- HNSW rather than IVFFlat: it can be built on an empty table and stays
-- accurate as rows are added (IVFFlat clusters are computed from the rows
-- present at build time and degrade without periodic rebuilds), and it has
-- a better speed/recall trade-off. Building and inserting are slower and
-- use more memory, which is fine at this application's scale. Cosine
-- distance matches how OpenAI embeddings are meant to be compared.
-- ---------------------------------------------------------------------------
ALTER TABLE document_chunks ADD COLUMN embedding vector(1536);

CREATE INDEX document_chunks_embedding_idx ON document_chunks
    USING hnsw (embedding vector_cosine_ops);

-- ---------------------------------------------------------------------------
-- ai_usage: tokens reported by the API, one row per request (or per
-- batch of embedding requests for one document). Content is never stored.
-- ---------------------------------------------------------------------------
CREATE TABLE ai_usage (
    id                BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id           BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- Kept when the document is deleted so totals stay correct.
    document_id       BIGINT      REFERENCES documents (id) ON DELETE SET NULL,
    operation         TEXT        NOT NULL,
    model             TEXT        NOT NULL,
    requests          INT         NOT NULL DEFAULT 1,
    prompt_tokens     INT         NOT NULL DEFAULT 0,
    completion_tokens INT         NOT NULL DEFAULT 0,
    total_tokens      INT         NOT NULL DEFAULT 0,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT ai_usage_operation_check CHECK (operation IN ('embedding', 'chat')),
    CONSTRAINT ai_usage_model_check     CHECK (length(model) BETWEEN 1 AND 200),
    CONSTRAINT ai_usage_counts_check    CHECK (
        requests >= 0 AND prompt_tokens >= 0 AND completion_tokens >= 0 AND total_tokens >= 0)
);

CREATE INDEX ai_usage_user_created_idx ON ai_usage (user_id, created_at);
