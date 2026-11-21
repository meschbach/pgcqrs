CREATE TABLE IF NOT EXISTS embedded_documents_384 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    identity            TEXT NOT NULL,
    event_id            BIGINT NOT NULL,
    text                TEXT NOT NULL,
    metadata            JSONB DEFAULT '{}',
    created_at          TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_encoder_id, identity)
);

CREATE TABLE IF NOT EXISTS embedded_vectors_384 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    document_id         BIGINT REFERENCES embedded_documents_384(id) ON DELETE CASCADE,
    vector              vector(384) NOT NULL,
    created_at          TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS embedded_vectors_384_vchordrq ON embedded_vectors_384 USING vchordrq (vector vector_cosine_ops);

CREATE TABLE IF NOT EXISTS embedded_documents_768 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    identity            TEXT NOT NULL,
    event_id            BIGINT NOT NULL,
    text                TEXT NOT NULL,
    metadata            JSONB DEFAULT '{}',
    created_at          TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_encoder_id, identity)
);

CREATE TABLE IF NOT EXISTS embedded_vectors_768 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    document_id         BIGINT REFERENCES embedded_documents_768(id) ON DELETE CASCADE,
    vector              vector(768) NOT NULL,
    created_at          TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS embedded_vectors_768_vchordrq ON embedded_vectors_768 USING vchordrq (vector vector_cosine_ops);

CREATE TABLE IF NOT EXISTS embedded_documents_1024 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    identity            TEXT NOT NULL,
    event_id            BIGINT NOT NULL,
    text                TEXT NOT NULL,
    metadata            JSONB DEFAULT '{}',
    created_at          TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_encoder_id, identity)
);

CREATE TABLE IF NOT EXISTS embedded_vectors_1024 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    document_id         BIGINT REFERENCES embedded_documents_1024(id) ON DELETE CASCADE,
    vector              vector(1024) NOT NULL,
    created_at          TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS embedded_vectors_1024_vchordrq ON embedded_vectors_1024 USING vchordrq (vector vector_cosine_ops);

CREATE TABLE IF NOT EXISTS embedded_documents_2560 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    identity            TEXT NOT NULL,
    event_id            BIGINT NOT NULL,
    text                TEXT NOT NULL,
    metadata            JSONB DEFAULT '{}',
    created_at          TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_encoder_id, identity)
);

CREATE TABLE IF NOT EXISTS embedded_vectors_2560 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    document_id         BIGINT REFERENCES embedded_documents_2560(id) ON DELETE CASCADE,
    vector              vector(2560) NOT NULL,
    created_at          TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS embedded_vectors_2560_vchordrq ON embedded_vectors_2560 USING vchordrq (vector vector_cosine_ops);

CREATE TABLE IF NOT EXISTS embedded_documents_4096 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    identity            TEXT NOT NULL,
    event_id            BIGINT NOT NULL,
    text                TEXT NOT NULL,
    metadata            JSONB DEFAULT '{}',
    created_at          TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_encoder_id, identity)
);

CREATE TABLE IF NOT EXISTS embedded_vectors_4096 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    document_id         BIGINT REFERENCES embedded_documents_4096(id) ON DELETE CASCADE,
    vector              vector(4096) NOT NULL,
    created_at          TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX IF NOT EXISTS embedded_vectors_4096_vchordrq ON embedded_vectors_4096 USING vchordrq (vector vector_cosine_ops);
