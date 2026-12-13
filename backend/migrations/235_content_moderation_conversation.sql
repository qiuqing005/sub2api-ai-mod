ALTER TABLE content_moderation_logs
    ADD COLUMN IF NOT EXISTS input_conversation TEXT
    CHECK (input_conversation IS NULL OR octet_length(input_conversation) <= 524288);

COMMENT ON COLUMN content_moderation_logs.input_conversation IS
    'Bounded versioned conversation snapshot, returned only by the admin raw-input detail endpoint.';
