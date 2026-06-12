# skbp — замер backpressure/write-stop SK (задача 1.2 / RFC D.5)

Измеряет на стенде (kind + Garage) два механизма write-stop пина:
- **(а) compute-GUC** `max_replication_apply_lag` (PG-форк; PGC_POSTMASTER, default -1=off) —
  мягкий троттлинг бэкендов циклами по 10 мс (`pgxn/neon/walproposer_pg.c`); apply-lag =
  `flush compute − remote_consistent_lsn pageserver'а` = ровно неусекаемый WAL на SK при отказе S3;
- **(б) SK-side hard-stop** `--max-timeline-disk-usage-bytes` (hadron-эра) — превышение валит
  WalAcceptor (write-stop с reconnect-чёрном walproposer'а).

Предпосылки (внесены задачей 1.2): SK `--remote-storage` (без него SK НИКОГДА не усекает WAL —
backup_lsn застывает на start_lsn), поле `maxTimelineDiskUsageBytes` в Safekeeper CR, env-ручка
`CP_EXTRA_PG_SETTINGS` (GUC задаётся только спекой при старте compute). Оператор с этими
изменениями должен быть задеплоен (`make test-e2e-stand`).

Отказ S3 = `kill -STOP` процессу garage (TCP-зависание — честная авария; emptyDir-данные целы;
`-CONT` возвращает). Trap гарантирует CONT при любом исходе.

## Сценарии
| Кмд | Что | Длит. |
|---|---|---|
| up / down | измерительный кластер `skbp` (свой storcon с отдельной placement-БД, PS, 3 SK, ветка) | мин |
| guc-on / guc-off | env на manager + пересоздание compute-пода + ассерт SHOW | ~1 мин |
| sk-limit \<bytes\>\|off | патч Safekeeper CR + rollout | ~1 мин |
| a2 | baseline: GUC on, БЕЗ аварии — усечение работает, троттл молчит | 8 мин |
| a | GUC on: 2 мин фон → s3-stop → 6 мин → s3-cont → 4 мин восстановление | 12 мин |
| b | GUC off + sk-limit 256MiB: s3-stop → load до hard-stop → s3-cont → восстановление | 12 мин |

Выходы: `out/<сценарий>/{load,watch}.csv` (темп коммитов; throttle_us/lsns/disk/limit-errors,
тик 5 с), `events.log`. Сценарии — под exclusive L1-flock.
