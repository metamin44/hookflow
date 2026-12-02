-- Migration unit 17: Phase 16B tenant-prefixed keyset pagination indexes for audit_logs (OD-16B-04).
CREATE INDEX idx_audit_org_occurred_id
    ON audit_logs (organization_id, occurred_at DESC, id DESC);

CREATE INDEX idx_audit_org_action_occurred
    ON audit_logs (organization_id, action, occurred_at DESC, id DESC);

CREATE INDEX idx_audit_org_target_occurred
    ON audit_logs (organization_id, target_type, target_id, occurred_at DESC, id DESC)
    WHERE target_type IS NOT NULL AND target_id IS NOT NULL;
