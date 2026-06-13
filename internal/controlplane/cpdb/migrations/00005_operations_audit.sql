-- P2.1 — outbox/operations + audit (§3.4/§4.4): monthly RANGE partitions, retention 90/365 (cron).
-- History is NOT on the hot path (lesson from Neon P1.10): only indexes for querying operations, not for gate/auth.
-- WITHOUT FK to projects/endpoints (append-only log, partitions are dropped by retention — an FK would get in the way).
-- WITHOUT a default partition: a range miss = a visible error (cron creates partitions ahead of time, P2.5).
-- idempotency_keys is a SEPARATE non-partitioned table: a range partition does not provide a global uniq,
-- and the Idempotency-Key (§3.4) requires global uniqueness.
-- +goose Up
-- Reusable helper: create a monthly partition if it does not yet exist. Called both here (initial ones)
-- and by the operator's runtime cron for future months (P2.5; recurring creation is NOT a migration).
-- SET search_path = public, pg_catalog: the cron (P2.5) may connect with a different/empty search_path (via
-- PgBouncer/under a different role §4.4); without pinning, unqualified `operations`/`audit` would not resolve → CREATE
-- PARTITION OF would fail, and due to the absence of a default partition ALL inserts of the new month would then fail
-- (the outbox is in the same tx as the domain write → all mutations rejected). public is the schema where goose places tables.
-- +goose StatementBegin
CREATE FUNCTION ensure_month_partition(parent_table text, month_start date) RETURNS void
    SET search_path = public, pg_catalog AS $$
DECLARE
    part_name text := format('%s_%s', parent_table, to_char(month_start, 'YYYY_MM'));
BEGIN
    EXECUTE format(
        'CREATE TABLE IF NOT EXISTS %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',
        part_name, parent_table,
        month_start::text,
        (month_start + interval '1 month')::date::text
    );
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TABLE operations (
    op_id           bigint GENERATED ALWAYS AS IDENTITY,
    project_id      bigint,
    endpoint_id     bigint,
    kind            text NOT NULL,
    status          text NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'finished', 'failed')),
    idempotency_key text,
    payload         jsonb NOT NULL DEFAULT '{}',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (created_at, op_id)
) PARTITION BY RANGE (created_at);
CREATE INDEX operations_project_idx ON operations (project_id, created_at);
CREATE INDEX operations_status_idx ON operations (status, created_at) WHERE status = 'running';

CREATE TABLE audit (
    audit_id     bigint GENERATED ALWAYS AS IDENTITY,
    principal_id bigint,
    action       text NOT NULL,
    target_kind  text,
    target_id    bigint,
    payload      jsonb NOT NULL DEFAULT '{}',
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (created_at, audit_id)
) PARTITION BY RANGE (created_at);
CREATE INDEX audit_principal_idx ON audit (principal_id, created_at);

-- Global uniqueness of the Idempotency-Key (the partitioned operations table does not provide it). NOT partitioned
-- (a range partition does not provide a global uniq on key). Lifecycle: pruning by cron (P2.5) DELETE by created_at
-- with a SHORT window (covers the client-retry horizon, e.g. 7–30 days) — deliberately < the operations retention
-- (90 days), so the key does not outlive its operations partition and op_id/op_created_at do not dangle "into nowhere".
CREATE TABLE idempotency_keys (
    key            text PRIMARY KEY,
    project_id     bigint,
    op_id          bigint NOT NULL,
    op_created_at  timestamptz NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idempotency_keys_created_idx ON idempotency_keys (created_at);  -- for time-based pruning (P2.5)

-- Initial partitions: the current month + the next 3 (beyond that — the runtime cron P2.5).
-- +goose StatementBegin
DO $$
DECLARE m date := date_trunc('month', now())::date;
BEGIN
    FOR i IN 0..3 LOOP
        PERFORM ensure_month_partition('operations', (m + (i || ' month')::interval)::date);
        PERFORM ensure_month_partition('audit',      (m + (i || ' month')::interval)::date);
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS idempotency_keys, audit, operations CASCADE;
DROP FUNCTION IF EXISTS ensure_month_partition(text, date);
