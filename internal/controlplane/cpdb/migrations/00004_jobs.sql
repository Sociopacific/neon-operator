-- P2.1 — fenced job queue (§4.3). Created by a single fenced transaction of the gate owner (state
-- transition + job row atomically); executed by compute-config via short-poll `FOR UPDATE SKIP LOCKED`,
-- re-checking epoch+generation before the HTTP call (zombie jobs are discarded by the executor).
-- +goose Up
CREATE TABLE jobs (
    job_id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    endpoint_id bigint NOT NULL REFERENCES endpoints(id) ON DELETE CASCADE,  -- endpoint gone → its jobs are garbage
    epoch       bigint NOT NULL,             -- epoch of the shard owner at enqueue time (fencing)
    generation  bigint NOT NULL DEFAULT 0,   -- endpoint generation (discard if the endpoint was re-woken §3.9)
    action      text NOT NULL CHECK (action IN ('configure', 'terminate', 'offload_lfc')),
    payload     jsonb NOT NULL DEFAULT '{}',
    state       text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'done', 'dropped')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    claimed_at  timestamptz,
    claimed_by  text
);
-- partial index for SKIP LOCKED polling by executors (pending only).
CREATE INDEX jobs_pending_idx ON jobs (job_id) WHERE state = 'pending';
CREATE INDEX jobs_endpoint_idx ON jobs (endpoint_id);
-- reclaim of stuck claims: an executor died with a job in 'running' — the sweeper searches by claimed_at (P4.x).
CREATE INDEX jobs_running_idx ON jobs (claimed_at) WHERE state = 'running';
-- Retention of terminal jobs (done/dropped) is NOT in the schema: pruning by the operator's cron (DELETE by created_at, P2.5),
-- the queue is not history (history is operations/audit, 00005). Partitioning jobs is not needed (queue volume is small).

-- +goose Down
DROP TABLE IF EXISTS jobs CASCADE;
