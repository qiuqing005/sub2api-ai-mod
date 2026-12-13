ALTER TABLE tls_fingerprint_profiles
    ADD COLUMN IF NOT EXISTS owner_account_id BIGINT REFERENCES accounts(id) ON DELETE CASCADE;

CREATE UNIQUE INDEX IF NOT EXISTS tls_fingerprint_profiles_owner_account_id_key
    ON tls_fingerprint_profiles (owner_account_id);
