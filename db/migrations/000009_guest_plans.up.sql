-- A temporary single-person planning container has no users, invites or memberships.
CREATE TABLE guest_plans (
    family_id UUID PRIMARY KEY REFERENCES families(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    revision BIGINT NOT NULL DEFAULT 1,
    example BOOLEAN NOT NULL,
    idle_seconds BIGINT NOT NULL CHECK (idle_seconds > 0),
    expires_at TIMESTAMPTZ NOT NULL,
    absolute_expires_at TIMESTAMPTZ NOT NULL,
    CHECK (expires_at <= absolute_expires_at)
);
CREATE INDEX guest_plans_expiry ON guest_plans(expires_at, family_id);

-- Only a credential-verified transaction sets the local plan ID. A pooled
-- connection reverts to an empty setting after transaction end.
CREATE VIEW planning_members AS
SELECT family_id, user_id, role FROM family_members
WHERE NULLIF(current_setting('ournezt.guest', true), '') IS NULL
UNION ALL
SELECT family_id, family_id, 'owner' FROM guest_plans
WHERE family_id = NULLIF(current_setting('ournezt.guest', true), '')::uuid;
