-- Phase 2: uploaded documents and collections.

-- ---------------------------------------------------------------------------
-- documents
-- File contents live on the local filesystem under DOCUMENT_STORAGE_PATH.
-- storage_key is a server-generated relative path ("<user id>/<random hex>");
-- the client's file name is kept only as display metadata.
-- ---------------------------------------------------------------------------
CREATE TABLE documents (
    id                BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id           BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    title             TEXT        NOT NULL,
    original_filename TEXT        NOT NULL,
    storage_key       TEXT        NOT NULL,
    file_type         TEXT        NOT NULL,
    content_type      TEXT        NOT NULL,
    size_bytes        BIGINT      NOT NULL,
    checksum_sha256   TEXT        NOT NULL,
    -- Processing lifecycle; text extraction (Phase 3) moves documents from
    -- pending through processing to ready or failed.
    status            TEXT        NOT NULL DEFAULT 'pending',
    status_message    TEXT        NOT NULL DEFAULT '',
    processed_at      TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT documents_title_check     CHECK (length(title) BETWEEN 1 AND 200),
    CONSTRAINT documents_filename_check  CHECK (length(original_filename) BETWEEN 1 AND 255),
    CONSTRAINT documents_storage_check   CHECK (storage_key ~ '^[0-9]+/[0-9a-f]{32}$'),
    CONSTRAINT documents_file_type_check CHECK (file_type IN ('pdf', 'docx', 'txt', 'md')),
    CONSTRAINT documents_size_check      CHECK (size_bytes > 0),
    CONSTRAINT documents_checksum_check  CHECK (checksum_sha256 ~ '^[0-9a-f]{64}$'),
    CONSTRAINT documents_status_check    CHECK (status IN ('pending', 'processing', 'ready', 'failed')),
    -- Lets collection_documents reference (id, user_id) so a link can only
    -- join a document and a collection owned by the same user.
    CONSTRAINT documents_id_user_key     UNIQUE (id, user_id)
);

CREATE UNIQUE INDEX documents_storage_key_key ON documents (storage_key);
CREATE INDEX documents_user_created_idx ON documents (user_id, created_at DESC, id DESC);
-- Small partial index for the Phase 3 processing queue.
CREATE INDEX documents_status_queue_idx ON documents (created_at) WHERE status IN ('pending', 'processing');

CREATE TRIGGER documents_set_updated_at
    BEFORE UPDATE ON documents
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- ---------------------------------------------------------------------------
-- collections
-- ---------------------------------------------------------------------------
CREATE TABLE collections (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id     BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name        TEXT        NOT NULL,
    description TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT collections_name_check        CHECK (length(name) BETWEEN 1 AND 100),
    CONSTRAINT collections_description_check CHECK (length(description) <= 500),
    CONSTRAINT collections_id_user_key       UNIQUE (id, user_id)
);

-- Collection names are unique per user, ignoring case.
CREATE UNIQUE INDEX collections_user_name_key ON collections (user_id, lower(name));

CREATE TRIGGER collections_set_updated_at
    BEFORE UPDATE ON collections
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- ---------------------------------------------------------------------------
-- collection_documents
-- Many-to-many link. user_id is part of both foreign keys, so the database
-- itself refuses to put a document into another user's collection.
-- ---------------------------------------------------------------------------
CREATE TABLE collection_documents (
    collection_id BIGINT      NOT NULL,
    document_id   BIGINT      NOT NULL,
    user_id       BIGINT      NOT NULL,
    added_at      TIMESTAMPTZ NOT NULL DEFAULT now(),

    PRIMARY KEY (collection_id, document_id),
    FOREIGN KEY (collection_id, user_id) REFERENCES collections (id, user_id) ON DELETE CASCADE,
    FOREIGN KEY (document_id, user_id) REFERENCES documents (id, user_id) ON DELETE CASCADE
);

CREATE INDEX collection_documents_document_idx ON collection_documents (document_id);
