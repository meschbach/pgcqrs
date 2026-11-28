CREATE TABLE IF NOT EXISTS documents_384 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    "key"       TEXT NOT NULL,
    event_id    BIGINT NOT NULL,
    text        TEXT NOT NULL,
    metadata    JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(encoding_id, "key")
);

CREATE TABLE IF NOT EXISTS vectors_384 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    document_id BIGINT NOT NULL REFERENCES documents_384(id) ON DELETE CASCADE,
    vector      vector(384) NOT NULL,
    created_at  TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS vectors_384_vchordrq ON vectors_384 USING vchordrq (vector vector_cosine_ops);

CREATE TABLE IF NOT EXISTS documents_768 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    "key"       TEXT NOT NULL,
    event_id    BIGINT NOT NULL,
    text        TEXT NOT NULL,
    metadata    JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(encoding_id, "key")
);

CREATE TABLE IF NOT EXISTS vectors_768 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    document_id BIGINT NOT NULL REFERENCES documents_768(id) ON DELETE CASCADE,
    vector      vector(768) NOT NULL,
    created_at  TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS vectors_768_vchordrq ON vectors_768 USING vchordrq (vector vector_cosine_ops);

CREATE TABLE IF NOT EXISTS documents_1024 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    "key"       TEXT NOT NULL,
    event_id    BIGINT NOT NULL,
    text        TEXT NOT NULL,
    metadata    JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(encoding_id, "key")
);

CREATE TABLE IF NOT EXISTS vectors_1024 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    document_id BIGINT NOT NULL REFERENCES documents_1024(id) ON DELETE CASCADE,
    vector      vector(1024) NOT NULL,
    created_at  TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS vectors_1024_vchordrq ON vectors_1024 USING vchordrq (vector vector_cosine_ops);

CREATE TABLE IF NOT EXISTS documents_2560 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    "key"       TEXT NOT NULL,
    event_id    BIGINT NOT NULL,
    text        TEXT NOT NULL,
    metadata    JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(encoding_id, "key")
);

CREATE TABLE IF NOT EXISTS vectors_2560 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    document_id BIGINT NOT NULL REFERENCES documents_2560(id) ON DELETE CASCADE,
    vector      vector(2560) NOT NULL,
    created_at  TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS vectors_2560_vchordrq ON vectors_2560 USING vchordrq (vector vector_cosine_ops);

CREATE TABLE IF NOT EXISTS documents_4096 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    "key"       TEXT NOT NULL,
    event_id    BIGINT NOT NULL,
    text        TEXT NOT NULL,
    metadata    JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(encoding_id, "key")
);

CREATE TABLE IF NOT EXISTS vectors_4096 (
    id          BIGSERIAL PRIMARY KEY,
    encoding_id BIGINT NOT NULL REFERENCES encodings(id) ON DELETE CASCADE,
    document_id BIGINT NOT NULL REFERENCES documents_4096(id) ON DELETE CASCADE,
    vector      vector(4096) NOT NULL,
    created_at  TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS vectors_4096_vchordrq ON vectors_4096 USING vchordrq (vector vector_cosine_ops);
