-- P2.1 — gate fleet (§4.3). lease and fence are SPLIT across tables: the heartbeat (FOR UPDATE on lease) and
-- the fenced anchor (FOR SHARE on fence) must not conflict, otherwise a hot shard would starve the heartbeat.
-- gate_state/routing_state use fillfactor<100 for HOT updates (§4.4). heartbeat_seq is monotonic — the
-- basis for restore detection (§8.11). Starts from the P1.1 prototype, extended with members/version/FK.
-- FK endpoint_id → endpoints ON DELETE CASCADE: this is derived runtime state of the endpoint; the normal
-- path is soft-delete (deleted_at) + teardown saga (§3.5), but on a final hard-delete/GC of the endpoint its
-- gate/routing rows disappear atomically (without CASCADE the hard-delete would be blocked by the FK — teardown undefined).
-- +goose Up
-- Shard leadership: a lease row with a heartbeat. Acquired by claiming (FOR UPDATE SKIP LOCKED), refreshed
-- by a batch heartbeat once every heartbeatSeconds; leadership is valid only while the heartbeat is fresh.
CREATE TABLE gate_shard_lease (
    shard_id      integer PRIMARY KEY,
    owner_id      text NOT NULL,
    epoch         bigint NOT NULL,
    heartbeat_seq bigint NOT NULL,
    expires_at    timestamptz NOT NULL
);

-- Fence anchor: updated ONLY on a shard claim (epoch increment). Fenced transactions take FOR SHARE —
-- a zombie ex-owner with a stale epoch will not get through. A separate row from lease (see above).
CREATE TABLE gate_shard_fence (
    shard_id integer PRIMARY KEY,
    owner_id text NOT NULL,
    epoch    bigint NOT NULL
);

-- Membership of gate-fleet replicas for cooperative rebalancing (HRW over live members, KIP-429).
CREATE TABLE gate_members (
    member_id      text PRIMARY KEY,
    joined_at      timestamptz NOT NULL DEFAULT now(),
    last_heartbeat timestamptz NOT NULL DEFAULT now()
);

-- Endpoint state in the gate. epoch = the shard owner's fencing version. fillfactor<100 for HOT updates.
CREATE TABLE gate_state (
    endpoint_id bigint PRIMARY KEY REFERENCES endpoints(id) ON DELETE CASCADE,
    shard_id    integer NOT NULL,
    state       text NOT NULL CHECK (state IN ('suspended', 'waking', 'active', 'suspending')),
    epoch       bigint NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now()
) WITH (fillfactor = 80);
CREATE INDEX gate_state_shard_idx ON gate_state (shard_id);

-- Routing (compute address). Stateless readers are proxy/pooler replicas (§4.3). version — for
-- poll-based invalidation of readers; generation — crypto identity/fencing of the woken compute (§3.7/§4.7).
CREATE TABLE routing_state (
    endpoint_id  bigint PRIMARY KEY REFERENCES endpoints(id) ON DELETE CASCADE,
    compute_addr text,
    server_name  text,
    generation   bigint NOT NULL DEFAULT 0,
    version      bigint NOT NULL,  -- assigned by the routing_state_version trigger (no DEFAULT — otherwise a double nextval)
    updated_at   timestamptz NOT NULL DEFAULT now()
) WITH (fillfactor = 80);
CREATE INDEX routing_state_version_idx ON routing_state (version);

CREATE TRIGGER routing_state_version BEFORE INSERT OR UPDATE ON routing_state FOR EACH ROW EXECUTE FUNCTION bump_version();

-- +goose Down
DROP TABLE IF EXISTS routing_state, gate_state, gate_members, gate_shard_fence, gate_shard_lease CASCADE;
