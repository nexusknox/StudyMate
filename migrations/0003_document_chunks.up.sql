-- Phase 3: text extraction, chunking and the processing queue.

-- ---------------------------------------------------------------------------
-- documents: processing bookkeeping and extraction results
-- ---------------------------------------------------------------------------
ALTER TABLE documents
    -- Number of times a worker has claimed the document since the last
    -- upload or manual retry. Transient failures are retried until a limit.
    ADD COLUMN processing_attempts   INT NOT NULL DEFAULT 0,
    -- When the current processing run started; used to recover documents
    -- left in 'processing' by a crashed or stopped server.
    ADD COLUMN processing_started_at TIMESTAMPTZ,
    -- NULL for formats without pages (DOCX, TXT, Markdown).
    ADD COLUMN page_count            INT,
    ADD COLUMN char_count            INT NOT NULL DEFAULT 0,
    ADD COLUMN chunk_count           INT NOT NULL DEFAULT 0,
    ADD CONSTRAINT documents_attempts_check    CHECK (processing_attempts >= 0),
    ADD CONSTRAINT documents_page_count_check  CHECK (page_count IS NULL OR page_count >= 0),
    ADD CONSTRAINT documents_char_count_check  CHECK (char_count >= 0),
    ADD CONSTRAINT documents_chunk_count_check CHECK (chunk_count >= 0);

-- ---------------------------------------------------------------------------
-- document_chunks
-- Normalized text split into overlapping pieces for retrieval. Offsets are
-- character (code point) positions in the document's normalized text.
-- user_id is denormalized so retrieval can filter by owner without a join;
-- the composite foreign key keeps it consistent with the document.
-- ---------------------------------------------------------------------------
CREATE TABLE document_chunks (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    document_id BIGINT      NOT NULL,
    user_id     BIGINT      NOT NULL,
    chunk_index INT         NOT NULL,
    content     TEXT        NOT NULL,
    char_start  INT         NOT NULL,
    char_end    INT         NOT NULL,
    -- First and last page the chunk covers; NULL when the format has no pages.
    page_start  INT,
    page_end    INT,
    -- Heading path such as "Chapter 2 > Photosynthesis", when known.
    section     TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),

    FOREIGN KEY (document_id, user_id) REFERENCES documents (id, user_id) ON DELETE CASCADE,
    CONSTRAINT document_chunks_position_key UNIQUE (document_id, chunk_index),
    CONSTRAINT document_chunks_index_check   CHECK (chunk_index >= 0),
    CONSTRAINT document_chunks_content_check CHECK (length(content) > 0),
    CONSTRAINT document_chunks_offsets_check CHECK (char_start >= 0 AND char_end > char_start),
    CONSTRAINT document_chunks_pages_check   CHECK (
        (page_start IS NULL AND page_end IS NULL)
        OR (page_start >= 1 AND page_end >= page_start)),
    CONSTRAINT document_chunks_section_check CHECK (length(section) <= 500)
);

CREATE INDEX document_chunks_user_idx ON document_chunks (user_id);
