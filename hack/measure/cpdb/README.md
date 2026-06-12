# cpdb — измерение профиля нагрузки CP-БД (задача 1.1 / RFC D.12)

Синтетика по модели RFC v1.16 §4.4: классы нагрузки с пуассоновскими open-loop приходами,
HDR-гистограммы p50/p99/p999 на класс, таймлайн CSV (тик 5 с). Схема — ПРОТОТИП эскиза §4.3/§4.4
(вход задачи 2.1, не финальная). План/результаты: `docs/plans/1.1.md`, `docs/results/1.1.md`.

## Компоненты
- `schema.sql` — прототип: gate_shard_lease/fence/state (fillfactor 80), role_secrets, jobs
  (partial-index под SKIP LOCKED), operations/audit (месячные range-партиции), endpoints, invalidations.
- `main.go` — генератор: verifier_read, connect_resolution, gate_fenced_update (точная fenced-пара
  §4.3 + job-insert), heartbeat (N×1 session-соединения МИМО пулера, advisory-локи), outbox_insert,
  audit_insert, poll_invalidation, job_poll (SKIP LOCKED). Через пулер — simple protocol
  (transaction mode несовместим с named prepared statements).
- `pgbouncer.ini` — transaction mode, pool_size 20, max_client_conn 1000; бинарь — own-build
  `neon-compute-node-v17:8f60b04` (PgBouncer 1.24.1 пина).
- `run.sh` — `up` (postgres:17 + pgbouncer, синхронный коммит, выделенный datadir) → `seed`
  (10⁵ endpoint'ов, K=256, N=4, партиции с данными) → сценарии → `down`.

## Сценарии
| Кмд | Что | Длит. |
|---|---|---|
| A | смесь всех классов на rates модели §4.4 | 10 мин |
| B | КОРРЕЛИРОВАННЫЙ wake-шторм: композитные wake-события (резолюция → fenced waking+job → fenced active + routing_state + invalidation, один endpoint) 100/с плато + budget-watch | 8 мин |
| Bha | тот же шторм на конфигурации с СИНХРОННОЙ репликой (норматив §4.4 HA; сперва `up-ha`) | 4 мин |
| C | ramp connect-резолюций 200→3200/с (верхняя оценка класса — выход D.12) | 5 мин |
| D | DETACH CONCURRENTLY + DROP и обычный DETACH партиций под смесью (события в D-events.log) | 6 мин |
| D2 | AEL-конвой: plain DETACH за долгим REPEATABLE READ-читателем; lock_timeout-рекомендация крона | 5 мин |
| E | смесь + fio randwrite **--direct=1 --fdatasync** на томе БД; ассерт ненулевого IO | 6 мин |
| advisory-demo | negative: advisory lock через transaction-пулер утекает (подтверждение N×1 §4.4) | сек |

Генератор — пуассоновский open-loop с АБСОЛЮТНЫМ расписанием (catch-up: диспетчерская стоимость не
сдвигает приходы); `meta.dispatched` в final.json — сверка достигнутого rate с целевым.
`statement_timeout=1s` на рабочих сессиях (дисциплина fenced-транзакций §4.3) ставится сидингом.

Сценарии берут exclusive flock на `/var/lock/neon-stand.lock` — nightly-гейт не стартует e2e
посреди замера. Результаты: `out/<label>-final.json`, `out/<label>-timeline.csv`, `out/host-*.txt`.

## Запуск
```bash
go build -o cpdb .
./run.sh up && ./run.sh seed
./run.sh A   # и т.д.
./run.sh down
```
