-- Migration unit 16: Phase 16A composite keyset index for event-filtered delivery listings
-- and event-detail delivery slices (GAP-19).
CREATE INDEX idx_deliveries_org_event_created
    ON deliveries (organization_id, event_id, created_at DESC, id DESC);
