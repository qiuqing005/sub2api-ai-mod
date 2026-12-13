CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_browser_preauth_id
    ON accounts ((extra->>'browser_id_preauth_id'))
    WHERE extra->>'browser_id_preauth_id' IS NOT NULL
      AND extra->>'browser_id_preauth_id' <> '';

-- Keep claims after a rebind or soft delete, so delayed retries cannot create
-- another account using an already consumed authorization.
CREATE TABLE IF NOT EXISTS browser_identity_claims (
    preauth_id TEXT PRIMARY KEY,
    account_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_browser_identity_claim_account
    ON browser_identity_claims (account_id);
INSERT INTO browser_identity_claims (preauth_id, account_id)
SELECT extra->>'browser_id_preauth_id', id FROM accounts
WHERE COALESCE(extra->>'browser_id_preauth_id', '') <> ''
ON CONFLICT (preauth_id) DO NOTHING;
