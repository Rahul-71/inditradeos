-- ============================================================================
-- IndiTradeOS — Step 4: account-scoped kill switch state
-- Migration: 002_step4.sql
--
-- The user-level PANIC switch lives in kill_switch_state. Step 4 also lets a
-- single trading account be halted (for example one live broker account while
-- a paper account keeps running). The two tables share the same shape rules.
-- ============================================================================

BEGIN;

CREATE TABLE account_kill_switch_state (
  account_id UUID PRIMARY KEY REFERENCES trading_accounts(id) ON DELETE CASCADE,
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  is_active BOOLEAN NOT NULL DEFAULT FALSE,
  reason TEXT,
  activated_at TIMESTAMPTZ,
  activated_by UUID REFERENCES users(id) ON DELETE RESTRICT,
  deactivated_at TIMESTAMPTZ,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT account_kill_switch_state_account_owner_fk
    FOREIGN KEY (account_id, user_id)
    REFERENCES trading_accounts (id, user_id) ON DELETE CASCADE,
  CONSTRAINT account_kill_switch_state_active_shape_chk CHECK (
    (is_active = TRUE AND activated_at IS NOT NULL)
    OR (is_active = FALSE AND activated_at IS NULL AND activated_by IS NULL)
  )
);

CREATE INDEX idx_account_kill_switch_state_active
  ON account_kill_switch_state (user_id)
  WHERE is_active;

CREATE TRIGGER trg_account_kill_switch_state_set_updated_at
BEFORE UPDATE ON account_kill_switch_state
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

COMMIT;
