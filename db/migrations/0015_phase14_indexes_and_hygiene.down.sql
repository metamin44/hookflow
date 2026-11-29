-- Reverse migration unit 15: Phase 14 Batch 1 database performance indexes and schema hygiene.

DROP INDEX idx_outbox_published_created;
DROP INDEX idx_deliveries_org_endpoint_completed;
DROP INDEX idx_deliveries_live_created;
DROP INDEX idx_outbox_publishing_locked;

CREATE OR REPLACE FUNCTION idem_assert_linked() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    current_event_id uuid;
BEGIN
    SELECT event_id
      INTO current_event_id
      FROM public.idempotency_records
     WHERE id = NEW.id;

    IF NOT FOUND THEN
        RETURN NEW;
    END IF;

    IF current_event_id IS NULL THEN
        RAISE EXCEPTION 'idempotency_record % committed without event_id', NEW.id
            USING ERRCODE = 'check_violation';
    END IF;

    RETURN NEW;
END $$;

ALTER TABLE organization_subscriptions
    DROP CONSTRAINT chk_org_subs_period,
    ADD CONSTRAINT chk_org_subs_period CHECK (
        current_period_end IS NULL OR current_period_end > current_period_start
    );
