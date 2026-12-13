-- The vector extension itself is left installed: it may have been created
-- by a superuser, and dropping it needs the same privileges.
DROP TABLE IF EXISTS ai_usage;

DROP INDEX IF EXISTS document_chunks_embedding_idx;
ALTER TABLE document_chunks DROP COLUMN IF EXISTS embedding;

DROP INDEX IF EXISTS documents_embedding_queue_idx;
ALTER TABLE documents
    DROP CONSTRAINT IF EXISTS documents_embedding_dimensions_check,
    DROP CONSTRAINT IF EXISTS documents_embedding_attempts_check,
    DROP CONSTRAINT IF EXISTS documents_embedding_status_check,
    DROP COLUMN IF EXISTS embedded_at,
    DROP COLUMN IF EXISTS embedding_dimensions,
    DROP COLUMN IF EXISTS embedding_model,
    DROP COLUMN IF EXISTS embedding_started_at,
    DROP COLUMN IF EXISTS embedding_attempts,
    DROP COLUMN IF EXISTS embedding_message,
    DROP COLUMN IF EXISTS embedding_status;
