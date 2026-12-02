-- Migration unit 18: Phase 16D bulk delivery retry idempotency table and API key pagination index.
-- IDs are application-generated UUIDv7: no UUID DEFAULT or generation function.

CREATE TABLE delivery_bulk_retry_requests (
    id              uuid        PRIMARY KEY,
    organization_id uuid        NOT NULL,
    idempotency_key text        NOT NULL,
    request_hash    bytea       NOT NULL,
    response_status smallint    NOT NULL,
    response_body   jsonb       NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL,

    CONSTRAINT fk_bulk_retry_org FOREIGN KEY (organization_id)
        REFERENCES organizations (id) ON DELETE CASCADE,

    CONSTRAINT uq_bulk_retry_org_key UNIQUE (organization_id, idempotency_key),

    CONSTRAINT chk_bulk_retry_key_len CHECK (
        char_length(idempotency_key) BETWEEN 1 AND 200
    ),
    CONSTRAINT chk_bulk_retry_hash_len CHECK (octet_length(request_hash) = 32),
    CONSTRAINT chk_bulk_retry_status CHECK (response_status BETWEEN 200 AND 299),
    CONSTRAINT chk_bulk_retry_expiry CHECK (expires_at > created_at)
);

CREATE INDEX idx_bulk_retry_expiry
    ON delivery_bulk_retry_requests (expires_at);

CREATE INDEX idx_api_keys_org_created_id
    ON api_keys (organization_id, created_at DESC, id DESC);
