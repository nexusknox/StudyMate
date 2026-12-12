DROP TABLE IF EXISTS document_chunks;

ALTER TABLE documents
    DROP CONSTRAINT IF EXISTS documents_chunk_count_check,
    DROP CONSTRAINT IF EXISTS documents_char_count_check,
    DROP CONSTRAINT IF EXISTS documents_page_count_check,
    DROP CONSTRAINT IF EXISTS documents_attempts_check,
    DROP COLUMN IF EXISTS chunk_count,
    DROP COLUMN IF EXISTS char_count,
    DROP COLUMN IF EXISTS page_count,
    DROP COLUMN IF EXISTS processing_started_at,
    DROP COLUMN IF EXISTS processing_attempts;
