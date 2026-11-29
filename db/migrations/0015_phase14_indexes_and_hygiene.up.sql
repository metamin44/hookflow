-- Migration unit 15: Phase 14 Batch 1 database performance indexes and schema hygiene (OD-P14-01).
-- Adds four targeted partial/composite indexes, tightens chk_org_subs_period NULL handling,
-- and makes idem_assert_linked() schema-portable without altering existing business data.

-- Fail closed if any existing organization_subscriptions row violates the stricter period invariant.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
          FROM organization_subscriptions
         WHERE current_period_end IS NOT NULL
           AND (current_period_start IS NULL OR current_period_end <= current_period_start)
    ) THEN
        RAISE EXCEPTION 'cannot tighten chk_org_subs_period while invalid organization_subscriptions period rows exist'
            USING ERRCODE = 'check_violation';
    END IF;
END $$;

ALTER TABLE organization_subscriptions
    DROP CONSTRAINT chk_org_subs_period,
    ADD CONSTRAINT chk_org_subs_period CHECK (
        current_period_end IS NULL
        OR (current_period_start IS NOT NULL AND current_period_end > current_period_start)
    );

-- Make the U44 deferred constraint trigger schema-portable instead of hardcoding public.
CREATE OR REPLACE FUNCTION idem_assert_linked() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    current_event_id uuid;
    row_count integer;
BEGIN
    EXECUTE format('SELECT event_id FROM %I.%I WHERE id = $1', TG_TABLE_SCHEMA, TG_TABLE_NAME)
       INTO current_event_id
      USING NEW.id;
    GET DIAGNOSTICS row_count = ROW_COUNT;

    IF row_count = 0 THEN
        RETURN NEW;
    END IF;

    IF current_event_id IS NULL THEN
        RAISE EXCEPTION 'idempotency_record % committed without event_id', NEW.id
            USING ERRCODE = 'check_violation';
    END IF;

    RETURN NEW;
END $$;

-- 1. Outbox T3 expired-lease reap: sargable range scan on publishing rows ordered by (locked_at, id).
CREATE INDEX idx_outbox_publishing_locked
    ON outbox_messages (locked_at, id)
    WHERE status = 'publishing';

-- 2. Recovery Sweep 4-pass keyset scan: live deliveries ordered by (created_at, id).
CREATE INDEX idx_deliveries_live_created
    ON deliveries (created_at, id)
    WHERE state IN ('pending', 'retrying');

-- 3. Operations endpoint health: trailing-50 streak and latest succeeded/failed delivery per endpoint.
CREATE INDEX idx_deliveries_org_endpoint_completed
    ON deliveries (organization_id, endpoint_id, completed_at DESC, id DESC)
    WHERE state IN ('succeeded', 'failed', 'expired');

-- 4. Outbox published-row retention purge: oldest-first scan of published rows without scanning live work.
CREATE INDEX idx_outbox_published_created
    ON outbox_messages (created_at, id)
    WHERE status = 'published';
