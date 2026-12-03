-- Migration 287: Migrate codex_identity_mode to codex_fingerprint_mode
-- Maps old key to new key: disabled -> off, device/session/full preserved as-is
-- Backfills fingerprint seed for accounts with device/session/full modes

-- Step 1: Update extra for accounts with codex_identity_mode set
-- Map 'disabled' -> 'off', preserve valid values (device/session/full)
UPDATE accounts
SET extra =
  CASE
    -- If codex_fingerprint_mode already exists, don't override
    WHEN extra ? 'codex_fingerprint_mode' THEN extra
    -- If codex_identity_mode is 'disabled', map to 'off'
    WHEN (extra ->> 'codex_identity_mode') = 'disabled' THEN
      extra || jsonb_build_object('codex_fingerprint_mode', 'off')
    -- If codex_identity_mode is a valid fingerprint mode, preserve it
    WHEN (extra ->> 'codex_identity_mode') IN ('device', 'session', 'full') THEN
      extra || jsonb_build_object('codex_fingerprint_mode', extra ->> 'codex_identity_mode')
    -- Otherwise, don't change anything
    ELSE extra
  END,
  updated_at = NOW()
WHERE deleted_at IS NULL
  AND extra ? 'codex_identity_mode'
  AND NOT (extra ? 'codex_fingerprint_mode');

-- Step 2: Backfill fingerprint seed for accounts with device/session/full mode
-- Only for accounts that now have a valid mode and don't already have a seed
UPDATE accounts
SET extra = extra || jsonb_build_object('codex_fingerprint_seed', gen_random_uuid()::text),
    updated_at = NOW()
WHERE deleted_at IS NULL
  AND (extra ->> 'codex_fingerprint_mode') IN ('device', 'session', 'full')
  AND NOT (extra ? 'codex_fingerprint_seed');
