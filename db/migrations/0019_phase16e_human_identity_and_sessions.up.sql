-- Migration unit 19: Phase 16E human sessions, organization invitations, user security events,
-- and organization member indexing.
-- Preserves organization_members.role ('owner', 'admin', 'member', 'viewer'),
-- preserves audit_logs.organization_id NOT NULL, and preserves api_keys nullable attribution FKs.
-- IDs are application-generated UUIDv7: no UUID DEFAULT or generation function.

CREATE TABLE user_sessions (
    id                     uuid        PRIMARY KEY,
    user_id                uuid        NOT NULL,
    active_organization_id uuid,
    token_hash             bytea       NOT NULL,
    ip                     inet,
    user_agent             text,
    created_at             timestamptz NOT NULL DEFAULT now(),
    last_seen_at           timestamptz NOT NULL DEFAULT now(),
    idle_expires_at        timestamptz NOT NULL,
    absolute_expires_at    timestamptz NOT NULL,
    revoked_at             timestamptz,

    CONSTRAINT fk_user_sessions_user FOREIGN KEY (user_id)
        REFERENCES users (id) ON DELETE CASCADE,
    CONSTRAINT fk_user_sessions_active_org FOREIGN KEY (active_organization_id)
        REFERENCES organizations (id) ON DELETE SET NULL,

    CONSTRAINT uq_user_sessions_token_hash UNIQUE (token_hash),
    CONSTRAINT chk_user_sessions_hash_len CHECK (octet_length(token_hash) = 32),
    CONSTRAINT chk_user_sessions_expiry CHECK (
        idle_expires_at > created_at AND absolute_expires_at >= idle_expires_at
    ),
    CONSTRAINT chk_user_sessions_ua_len CHECK (
        user_agent IS NULL OR char_length(user_agent) <= 512
    )
);

CREATE INDEX idx_user_sessions_user_live
    ON user_sessions (user_id, created_at DESC, id DESC)
    WHERE revoked_at IS NULL;

CREATE INDEX idx_user_sessions_expiry
    ON user_sessions (absolute_expires_at, id);

CREATE TABLE organization_invitations (
    id                  uuid        PRIMARY KEY,
    organization_id     uuid        NOT NULL,
    email               text        NOT NULL,
    role                text        NOT NULL,
    token_hash          bytea       NOT NULL,
    invited_by_user_id  uuid,
    accepted_by_user_id uuid,
    expires_at          timestamptz NOT NULL,
    accepted_at         timestamptz,
    revoked_at          timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT fk_org_invitations_org FOREIGN KEY (organization_id)
        REFERENCES organizations (id) ON DELETE CASCADE,
    CONSTRAINT fk_org_invitations_invited_by FOREIGN KEY (invited_by_user_id)
        REFERENCES users (id) ON DELETE SET NULL,
    CONSTRAINT fk_org_invitations_accepted_by FOREIGN KEY (accepted_by_user_id)
        REFERENCES users (id) ON DELETE SET NULL,

    CONSTRAINT uq_org_invitations_token_hash UNIQUE (token_hash),
    CONSTRAINT uq_org_invitations_org_id UNIQUE (organization_id, id),
    CONSTRAINT chk_org_invitations_hash_len CHECK (octet_length(token_hash) = 32),
    CONSTRAINT chk_org_invitations_email_len CHECK (char_length(email) BETWEEN 3 AND 254),
    CONSTRAINT chk_org_invitations_role CHECK (role IN ('owner', 'admin', 'member', 'viewer')),
    CONSTRAINT chk_org_invitations_expiry CHECK (expires_at > created_at),
    CONSTRAINT chk_org_invitations_state CHECK (NOT (accepted_at IS NOT NULL AND revoked_at IS NOT NULL))
);

CREATE UNIQUE INDEX uq_org_invitations_live_email
    ON organization_invitations (organization_id, lower(email))
    WHERE accepted_at IS NULL AND revoked_at IS NULL;

CREATE INDEX idx_org_invitations_org_created
    ON organization_invitations (organization_id, created_at DESC, id DESC);

CREATE INDEX idx_org_invitations_expiry
    ON organization_invitations (expires_at, id);

CREATE TABLE user_security_events (
    id          uuid        PRIMARY KEY,
    user_id     uuid,
    event_type  text        NOT NULL,
    outcome     text        NOT NULL,
    ip          inet,
    user_agent  text,
    metadata    jsonb       NOT NULL DEFAULT '{}'::jsonb,
    occurred_at timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT fk_user_sec_events_user FOREIGN KEY (user_id)
        REFERENCES users (id) ON DELETE SET NULL,

    CONSTRAINT chk_user_sec_events_type_len CHECK (char_length(event_type) BETWEEN 1 AND 120),
    CONSTRAINT chk_user_sec_events_outcome CHECK (outcome IN ('success', 'failure', 'blocked')),
    CONSTRAINT chk_user_sec_events_ua_len CHECK (
        user_agent IS NULL OR char_length(user_agent) <= 512
    )
);

CREATE INDEX idx_user_sec_events_user_time
    ON user_security_events (user_id, occurred_at DESC, id DESC)
    WHERE user_id IS NOT NULL;

CREATE INDEX idx_user_sec_events_type_time
    ON user_security_events (event_type, occurred_at DESC, id DESC);

CREATE INDEX idx_members_org_role
    ON organization_members (organization_id, role);

CREATE INDEX idx_members_org_created_id
    ON organization_members (organization_id, created_at DESC, id DESC);
