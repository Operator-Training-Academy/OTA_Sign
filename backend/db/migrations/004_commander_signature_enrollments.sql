CREATE TABLE IF NOT EXISTS commander_signature_enrollments (
    user_id UUID PRIMARY KEY REFERENCES users(id),
    encrypted_data BYTEA NOT NULL,
    nonce BYTEA NOT NULL,
    filename TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size_bytes INTEGER NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
