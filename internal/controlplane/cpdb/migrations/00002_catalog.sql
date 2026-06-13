-- P2.1 — catalog core (§3.4): principals, projects, branches, endpoints, databases, roles,
-- role_secrets, quotas, project_acl. version columns + bump_version trigger for poll-based invalidation.
-- role_secrets is scoped to the branch (§4.1). History is NOT here (operations/audit are partitioned, 00005) —
-- the hot path goes through the PK/indexes of the active tables (lesson from Neon P1.10).
-- +goose Up
CREATE TABLE principals (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind         text NOT NULL CHECK (kind IN ('api_key', 'jwt')),
    display_name text NOT NULL,
    secret_hash  text,                         -- argon2/bcrypt hash of the API key; NULL for a JWT issuer
    created_at   timestamptz NOT NULL DEFAULT now(),
    disabled_at  timestamptz,
    version      bigint NOT NULL  -- version: assigned ONLY by the bump_version trigger (no DEFAULT — otherwise a double nextval)
);

CREATE TABLE projects (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_principal_id bigint NOT NULL REFERENCES principals(id),
    name               text NOT NULL,
    region             text,
    created_at         timestamptz NOT NULL DEFAULT now(),
    deleted_at         timestamptz,
    version            bigint NOT NULL  -- version: assigned ONLY by the bump_version trigger (no DEFAULT — otherwise a double nextval)
);
CREATE UNIQUE INDEX projects_owner_name_uq ON projects (owner_principal_id, name) WHERE deleted_at IS NULL;

CREATE TABLE branches (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id       bigint NOT NULL REFERENCES projects(id),
    parent_branch_id bigint REFERENCES branches(id),
    parent_lsn       pg_lsn,                    -- branch point; NULL for the root branch
    name             text NOT NULL,
    protected        boolean NOT NULL DEFAULT false,
    lifecycle        text NOT NULL DEFAULT 'active' CHECK (lifecycle IN ('active', 'archived', 'detached')),
    created_at       timestamptz NOT NULL DEFAULT now(),
    deleted_at       timestamptz,
    version          bigint NOT NULL  -- version: assigned ONLY by the bump_version trigger (no DEFAULT — otherwise a double nextval)
);
CREATE UNIQUE INDEX branches_project_name_uq ON branches (project_id, name) WHERE deleted_at IS NULL;
CREATE INDEX branches_project_idx ON branches (project_id);
CREATE INDEX branches_parent_idx ON branches (parent_branch_id);

CREATE TABLE endpoints (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    branch_id  bigint NOT NULL REFERENCES branches(id),
    name       text NOT NULL,
    type       text NOT NULL DEFAULT 'primary' CHECK (type IN ('primary', 'read_replica')),
    pooler     boolean NOT NULL DEFAULT false,
    settings   jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    version    bigint NOT NULL  -- version: assigned ONLY by the bump_version trigger (no DEFAULT — otherwise a double nextval)
);
CREATE INDEX endpoints_branch_idx ON endpoints (branch_id);
-- one primary per branch (§3.4)
CREATE UNIQUE INDEX endpoints_one_primary_uq ON endpoints (branch_id)
    WHERE type = 'primary' AND deleted_at IS NULL;
CREATE INDEX endpoints_version_idx ON endpoints (version);

CREATE TABLE databases (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    branch_id  bigint NOT NULL REFERENCES branches(id),
    name       text NOT NULL,
    owner_role text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    version    bigint NOT NULL  -- version: assigned ONLY by the bump_version trigger (no DEFAULT — otherwise a double nextval)
);
CREATE UNIQUE INDEX databases_branch_name_uq ON databases (branch_id, name) WHERE deleted_at IS NULL;

CREATE TABLE roles (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    branch_id  bigint NOT NULL REFERENCES branches(id),
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    version    bigint NOT NULL  -- version: assigned ONLY by the bump_version trigger (no DEFAULT — otherwise a double nextval)
);
CREATE UNIQUE INDEX roles_branch_name_uq ON roles (branch_id, name) WHERE deleted_at IS NULL;

-- SCRAM verifiers (§4.1): scoped to the branch, not the endpoint; cleartext is not stored.
-- verifier is in pg_authid format: 'SCRAM-SHA-256$<iter>:<salt>$<StoredKey>:<ServerKey>'.
CREATE TABLE role_secrets (
    branch_id   bigint NOT NULL REFERENCES branches(id),
    role_name   text NOT NULL,
    verifier    text NOT NULL,
    valid_until timestamptz,
    version     bigint NOT NULL,  -- assigned ONLY by the bump_version trigger (no DEFAULT — otherwise a double nextval)
    PRIMARY KEY (branch_id, role_name)
);
CREATE INDEX role_secrets_version_idx ON role_secrets (version);  -- hot path for poll-based invalidation

CREATE TABLE quotas (
    project_id    bigint PRIMARY KEY REFERENCES projects(id),
    max_branches  integer,
    max_endpoints integer,
    max_storage_bytes bigint,
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE project_acl (
    project_id   bigint NOT NULL REFERENCES projects(id),
    principal_id bigint NOT NULL REFERENCES principals(id),
    role         text NOT NULL CHECK (role IN ('owner', 'member', 'viewer')),
    PRIMARY KEY (project_id, principal_id)
);

-- version triggers (bump on insert/update). BEFORE — so that NEW.version is written into the row.
CREATE TRIGGER principals_version   BEFORE INSERT OR UPDATE ON principals   FOR EACH ROW EXECUTE FUNCTION bump_version();
CREATE TRIGGER projects_version     BEFORE INSERT OR UPDATE ON projects     FOR EACH ROW EXECUTE FUNCTION bump_version();
CREATE TRIGGER branches_version     BEFORE INSERT OR UPDATE ON branches     FOR EACH ROW EXECUTE FUNCTION bump_version();
CREATE TRIGGER endpoints_version    BEFORE INSERT OR UPDATE ON endpoints    FOR EACH ROW EXECUTE FUNCTION bump_version();
CREATE TRIGGER databases_version    BEFORE INSERT OR UPDATE ON databases    FOR EACH ROW EXECUTE FUNCTION bump_version();
CREATE TRIGGER roles_version        BEFORE INSERT OR UPDATE ON roles        FOR EACH ROW EXECUTE FUNCTION bump_version();
CREATE TRIGGER role_secrets_version BEFORE INSERT OR UPDATE ON role_secrets FOR EACH ROW EXECUTE FUNCTION bump_version();

-- +goose Down
DROP TABLE IF EXISTS project_acl, quotas, role_secrets, roles, databases, endpoints, branches, projects, principals CASCADE;
