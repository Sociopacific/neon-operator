# docs/research — предварительные исследования под будущие задачи

Каталог **входных материалов** для канонических циклов `/execute-task`. Произведены research-субагентами
2026-06-11 по явному запросу пользователя («параллельная подготовка почвы»). **Это не планы**: каждый
файл потребляется шагами 1–3 цикла своей задачи, выводы выборочно перепроверяются (особенно
file:line-цитаты пина), адверсариальное ревью шага 7 остаётся с открытым мандатом — research не
пре-сидит его. Чем дальше фаза, тем выше протухаемость (дизайн-детали плывут за числами Ф1 и версиями
RFC; карты архива/пина живут дольше).

| Файл | Питает задачи | Ключевые находки (сломы/решения) |
|---|---|---|
| [0.3c-ci.md](0.3c-ci.md) | 0.3c | systemd+скрипты (этап 1), Forgejo — runner-up на 0.7; замки L1/L2; digest-sync drift-check; найдено: 15 незапушенных коммитов на публичном origin, registry открыт на запись LAN (0.0.0.0:5000), 632 GB reclaimable buildx-кэша, gitlink'и субмодулей не сверяются с upstream-pin.md |
| [0.5-pin-facts.md](0.5-pin-facts.md) | 0.5 (ядро), RFC v1.16 | **5 сломов RFC**: `get_role_secret` — не маршрут; `block_public/vpc_connections` (не block_*); store-passwords = PG-расширение `neon` (PATCH на `neon.console_url`); cancellation = Redis KV (не pub/sub); `/configure` требует `compute_ctl_config`. Дрейф контрактных зон июль→пин = **0** (вход 2.9) |
| [0.6-stub-cplane.md](0.6-stub-cplane.md) | 0.6 | Стаб = `internal/controlplane` + 3 маршрута + Bearer (auth сейчас нет); proxy-бинарь уже в own-build; SCRAM-верификатор — stdlib; CP-БД стабу не нужна (перенос с 0.6); `cmd/controlplane` не существует (CLAUDE.md устарел) |
| [0.7-contract-ci.md](0.7-contract-ci.md) | 0.7 | **Живой smoke E.1**: own-build proxy + стаб + psql → SELECT 1; ClientKey-кодпас доказан; auth-до-wake доказан; форма — `test/contract/` + in-process стаб; бамп-джоб E.7 по шагам; «дрейф между бампами = 0» подтверждён с нюансами (пересборка невоспроизводима побитово — тесты гонять на образах из registry) |
| [0.8-upstream-pr.md](0.8-upstream-pr.md) | 0.8, 1.9 | Два PR (1a peer_addr ~6 строк — у proxy-зоны живой ревьюер, #12899 смержен за 4 дня; 1b auth-outcome opt-in — tombstone для 2.9/5.7); gh залогинен, CLA/DCO нет; оговорка кэш-сэмплирования peer-IP; rate-cap для 1b обязателен (иначе сам PR — DoS-вектор) |
| [1.1-1.4-measure-gates.md](1.1-1.4-measure-gates.md) | 1.1–1.4, 2.1, 2.2, 2.5 | Общий Go-каркас pgx+HDR (строится в 1.1); схема-прототип D.12 = вход 2.1; **SK-side hard-stop по диску на пине** (нет в RFC, альтернатива GUC); backpressure-GUC = PGC_POSTMASTER, диск SK защищает apply_lag; `heatmap_period=0` по умолчанию (прогрев secondary выключен); off-by-one «1.2 гейтит 2.4→2.5»; `max_prepared_statements=0` в конфиге Neon |
| [1.5-1.8-measure-gates.md](1.5-1.8-measure-gates.md) | 1.5–1.8, 2.5, 3.7 | 1.5 ← 0.6+0.7 (жёстко); archived≠offloaded (выгода только после offload — правка §3.6); SK eviction `enable_offload=false`; unarchive цепочки апстрим НЕ оркеструет (leaves-first — наша); compute_ctl сам отдаёт pool-wait и компонентные тайминги (`/metrics.json`, `wait_for_spec_ms`); auth_query-конфиг пина — анти-пример для нашего auth_file; облачная неделя №1 = 1.7 + точки 1.8, и ничего больше |
| [2.1-2.9-phase2.md](2.1-2.9-phase2.md) | Ф2 | Архив = эволюционировавший MVP (те же 5 CRD): схемы CP-БД/PKI/watermark в нём НЕТ; богатейший перенос — 2.5 (SK remote-storage, JWT-auth, node-lifecycle) и CEL/admission-паттерны (2.3); API-слой Ф2 = rewrite, реконсилеры = эволюция ≥70%; порядок 1.1→2.1→…; group `<vendor>` — вопрос пользователю |

## Не покрыто (осознанно)

- **1.9–1.10** — лёгкие: 1.9 (дизайн D.22 + PR №2–3) питается 0.8-research (механика PR) и
  0.5-research (поля `/status`, SQL-зонд вместо отсутствующих счётчиков); 1.10 — формат отчёта,
  правило «окружение рядом с каждым числом» (roadmap, сквозные правила).
- **Ф3+** — не ресерчилось: протухнет почти целиком (зависит от чисел Ф1, решения 2.9 и RFC-ревизий).
  Конвейер остановлен здесь намеренно.
