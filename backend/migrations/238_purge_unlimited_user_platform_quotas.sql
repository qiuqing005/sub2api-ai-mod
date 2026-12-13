-- Kept as a migration marker for the upstream cleanup proposal.
-- Existing NULL-only rows are semantically equivalent to no quota row, but
-- deleting them is unnecessary data churn during an application upgrade.
SELECT 1;
