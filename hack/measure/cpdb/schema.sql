-- 1.1/D.12 — ПРОТОТИП схемы CP-БД по эскизу RFC v1.16 §4.3/§4.4.
-- Валидирует МОДЕЛЬ нагрузки; финальная схема создаётся в 2.1 и стартует от этого прототипа.

-- каталог (для масштаба и domain-записи outbox-транзакций)
CREATE TABLE endpoints (
  endpoint_id bigint PRIMARY KEY,
  branch_id   bigint NOT NULL,
  name        text NOT NULL,
  updated_at  timestamptz NOT NULL DEFAULT now()
);

-- SCRAM-верификаторы ролей (класс: чтения cache-miss, §4.4)
CREATE TABLE role_secrets (
  role_id     bigint PRIMARY KEY,
  endpoint_id bigint NOT NULL,
  verifier    text NOT NULL,
  updated_at  timestamptz NOT NULL DEFAULT now()
);

-- лидерство gate-шардов (§4.3): lease и fence РАЗВЕДЕНЫ по строкам (heartbeat vs FOR SHARE-якорь)
CREATE TABLE gate_shard_lease (
  shard_id      int PRIMARY KEY,
  owner_id      text NOT NULL,
  epoch         bigint NOT NULL,
  heartbeat_seq bigint NOT NULL,
  expires_at    timestamptz NOT NULL
);

CREATE TABLE gate_shard_fence (
  shard_id int PRIMARY KEY,
  owner_id text NOT NULL,
  epoch    bigint NOT NULL
);

-- gate-state endpoint'ов: fillfactor<100 под HOT-апдейты (§4.4)
CREATE TABLE gate_state (
  endpoint_id bigint PRIMARY KEY,
  shard_id    int NOT NULL,
  state       text NOT NULL,
  epoch       bigint NOT NULL,
  updated_at  timestamptz NOT NULL DEFAULT now()
) WITH (fillfactor = 80);

-- routing state (stateless-читатели: прокси/пулер-реплики, §4.3)
CREATE TABLE routing_state (
  endpoint_id  bigint PRIMARY KEY,
  compute_addr text,
  updated_at   timestamptz NOT NULL DEFAULT now()
) WITH (fillfactor = 80);

-- fenced job-очередь (§4.3): создаётся fenced-транзакцией, исполняет compute-config (SKIP LOCKED)
CREATE TABLE jobs (
  job_id      bigserial PRIMARY KEY,
  endpoint_id bigint NOT NULL,
  epoch       bigint NOT NULL,
  action      text NOT NULL,
  state       text NOT NULL DEFAULT 'pending',
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX jobs_pending_idx ON jobs (job_id) WHERE state = 'pending';

-- инвалидации для poll-класса (§4.1: pooler-host-агенты, compute-config)
CREATE TABLE invalidations (
  inval_id   bigserial PRIMARY KEY,
  kind       text NOT NULL,
  key        bigint NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- operations/audit — месячные range-партиции (§4.4); PK включает ключ партиционирования
CREATE TABLE operations (
  op_id       bigserial,
  endpoint_id bigint,
  kind        text NOT NULL,
  status      text NOT NULL DEFAULT 'running',
  payload     jsonb,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (created_at, op_id)
) PARTITION BY RANGE (created_at);

CREATE TABLE audit (
  audit_id   bigserial,
  principal  text NOT NULL,
  action     text NOT NULL,
  details    jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (created_at, audit_id)
) PARTITION BY RANGE (created_at);
