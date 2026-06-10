# RFC: Архитектура production-grade Kubernetes-оператора для self-hosted Neon

**Статус:** Draft v1.5 — на ревью. Полностью самодостаточный документ.
**Дата:** 10 июня 2026.
**Вытесняет:** MVP `lovablelabs/neon-operator` (изначально Molnett).

---

## 0. TL;DR

- **Две плоскости.** *Reconciliation plane* (ленивая, level-triggered, переживает простой оператора): CRD-реконсилеры, оркестраторы саг drain/upgrade/GC, scrubber-кроны. *Runtime plane* (always-on, на пути данных, со своими SLO): прокси-флот, подсистема аутентификации, шардированный gate-флот, пулер-флот, compute-config API, тёплые пулы compute, HA conversion-вебхук, storage controller, pageservers, safekeepers. Ничто из reconciliation plane не стоит на синхронном пути запроса.
- **Жёсткая граница API.** Kubernetes CRD описывают только инфраструктуру: `NeonCluster`, `PageserverSet`, `SafekeeperSet`, `RouterFleet`, `PoolerFleet`, `ComputePool`, `BackupPolicy`. Продуктовый каталог — projects, branches, endpoints, databases, roles, credentials, quotas, operations — живёт в control-plane-БД за REST/gRPC API. Один режим работы, один источник истины на каждую сущность. Декларативный фасад каталога (тонкие CRD-клиенты API) — опциональное расширение пост-GA, не источник истины.
- **Control-plane-БД** (BYO PostgreSQL, отдельная от placement-БД storage controller): SCRAM-верификаторы ролей, gate-state с epoch-fencing, routing state, operations/outbox, каталог, audit. Кардинальность и частота записи каталога (10⁴–10⁵ веток/endpoint'ов, статус меняется на каждый wake/suspend) — нагрузка для транзакционной БД, а не для etcd (квота etcd по умолчанию 2 GiB, рекомендуемый максимум 8 GiB; стоимость LIST/watch растёт с объёмом выдачи). Ёмкостная модель, партиционирование operations/audit и connection-бюджет — §4.4; защита от деструктивного GC после восстановления БД из бэкапа — restore-карантин (§8.11).
- **Gate — шардированный флот, лидерство DB-native.** Endpoint'ы партиционируются consistent hashing'ом на K шардов; владение шардами распределено по N репликам gate-флота. Лидерство шарда — lease-строка + advisory-lock в самой control-plane-БД с heartbeat'ом: лидерство и состояние живут в одном домене отказа (реплика, потерявшая БД, теряет и владение). Per-shard epoch-fencing; failover локализован затронутыми шардами (пауза wake ≤ ~3 с, zombie-кейс ≤ 6 с, доля ≈1/N флота); плановый деплой — graceful drain шардов без паузы.
- **Auth-до-wake.** Прокси терминирует SCRAM и аутентифицирует по stored-верификатору из control-plane-БД до любого обращения к compute; wake вызывается только после успешной аутентификации (модель зафиксирована по исходникам прокси Neon, §4.1). Неудачная аутентификация не будит compute; per-source-IP лимит стоит первым, до per-endpoint bucket'а — спрей чужого SNI мусорными паролями выедает бюджет атакующего IP, а не auth-бюджет жертвы.
- **Pooled-путь данных специфицирован.** Pooled-endpoint'ы — отдельное SNI-имя (`-pooler`) на listener'е пулер-флота: client → pooler → compute, пулер терминирует TLS и SCRAM по `auth_file` (сгенерирован из stored-верификаторов) **до** инициирования wake; к compute — SCRAM pass-through при verifier-identity-инварианте (один и тот же верификатор в `role_secrets` ↔ `auth_file` ↔ `pg_authid` compute).
- **Suspend без гонок.** Конвейер: закрытие ingress → admission-барьер (PAUSE пулеров; для прямых сессий — честная terminate/block-семантика, §3.9) → дренаж → финальная проверка под барьером при нуле клиентских сессий → terminate. Шард-владелец gate с fencing-токенами (epoch) — зависший старый владелец не может писать.
- **Профили `lite` (default) / `full`.** `lite` — обычные поды, scale-to-zero, in-place resize (GA в Kubernetes 1.35); resize-up без рестарта гарантируется только при наличии headroom, который оператор обеспечивает balloon-подами. `full` — NeonVM (QEMU/KVM), плавный RAM-автоскейл и live-миграция; требует bare-metal/KVM-узлов.
- **Пулер-флот — tiered.** Shared-ярус: PgBouncer multi-instance + `so_reuseport`, endpoint'ы распределены consistent hashing'ом по инстансам, `auth_file` генерируется из хранилища верификаторов. Dedicated-ярус для крупных тенантов; PgDog — опциональный provider. PgCat исключён (стагнация с конца 2024).
- **Тёплый пул — по формуле.** `warm_target(size) ≥ peak_wake_rate(size) × replenish_time_p99 × 1.5`; pre-pull образов DaemonSet'ом выводит image pull из критического пути; авторазмер от EWMA wake-rate; алерты по «прогнозу до исчерпания». Честный TCO-пол всегда-включённых компонентов зафиксирован (§3.7): для крошечных инсталляций alwaysOn-профиль дешевле.
- **Отказ S3 отсечён.** Sizing дисков safekeeper по формуле от write-rate × целевого времени переживания отказа; backpressure-дефолты дают управляемый write-stop при ~80% диска вместо краха; алерты по «времени до заполнения».
- **Компоненты Neon — немодифицированный апстрим, образы собственной сборки.** Публичные образы `neondatabase/*` не обновляются с сентября 2025 (§2), поэтому пин — конкретный коммит апстрима, из которого собственный CI-pipeline воспроизводимо собирает образы (digest — из собственного registry); никаких форков и никакой сборки из соседнего клона. Обновление пина — штатная процедура с contract-drift CI (Приложение E). S3-совместимое хранилище и PostgreSQL — внешние (BYO).
- **Скоуп продуктовой части:** каталог, роли/credentials и machine-API — в скоупе (без них wake-on-connect и аутентификация не работают). Пользовательский слой — UI, биллинг, организации/SSO — вне скоупа; API спроектирован так, чтобы такой слой ставился сверху.

---

## 1. Мотивация, цели и не-цели

### 1.1 Контекст
MVP-оператор (Go, kubebuilder/controller-runtime; после Go-rewrite — CRD `Cluster`/`Project`/`Branch`/`Pageserver`/`Safekeeper` в группе `neon.oltp.molnett.org`, статусы на conditions; HTTP-control-plane встроен в под оператора и уже обслуживает `GET /compute/api/v2/computes/{id}/spec`, `/notify-attach`, `/notify-safekeepers`) разворачивает компоненты Neon, но остаётся уровнем dev/test: compute работают постоянно (нет scale-to-zero), прокси/пулер-слоя и auth-до-wake нет, шардинг ручной (генератор спеки compute при >1 шарда теряет все, кроме последнего), namespace `neon` захардкожен, требуется строгий порядок создания ресурсов, GC tenants/timelines и drain pageserver'ов — открытые issues (#10, #21). Этот RFC задаёт архитектуру замены, рассчитанной на производственную эксплуатацию при колоссальной нагрузке: десятки тысяч проектов/веток/endpoint'ов на инсталляцию.

### 1.2 Цели
1. Полный паритет serverless-ценности с облачным Neon: scale-to-zero, wake-on-connect, мгновенные CoW-ветки, PITR через ветки, read-реплики, пулинг, автоскейлинг.
2. Масштаб 10⁴–10⁵ веток/endpoint'ов на кластер без деградации control plane.
3. Level-triggered реконсиляция: ресурсы создаются в любом порядке; падение оператора не влияет на трафик.
4. Внешние S3 и PostgreSQL (BYO) как данность; оператор ими не управляет.
5. Безопасное удаление с retention и фоновым GC; мультитенантность с квотами; безопасность по умолчанию.
6. Низкий барьер установки: дефолтный профиль работает на типовом managed K8s без bare-metal.

### 1.3 Не-цели
- Форки Postgres/pageserver/safekeeper — только апстрим Neon.
- Управление жизненным циклом внешнего S3 и внешних PostgreSQL (их HA/бэкап — зона пользователя).
- Пользовательский продуктовый слой: UI, биллинг, организации/SSO. Machine-API каталога — в скоупе; человеческий слой ставится сверху (граница зафиксирована в §3.2).
- Serverless-драйвер (SQL over HTTP/WebSocket) — пост-GA (§11, M6).
- Кросс-региональная репликация до GA.

---

## 2. Основания (prior art, проверенные факты на июнь 2026)

**Аутентификация и роутинг прокси Neon (по исходникам `neondatabase/neon`, каталог `proxy/`).** Поток `authenticate_with_password` (`proxy/src/serverless/backend.rs`): (1) `get_endpoint_access_control` — IP-allowlist и VPC/public-проверки; (2) per-endpoint rate-limiter; (3) `get_role_secret` — выборка stored SCRAM-верификатора из control plane; ответ `None` → отказ «authentication info not found» **без обращения к compute**; (4) `validate_password_and_exchange` — SCRAM-обмен локально на выделенном thread-pool; (5) **только при успехе** — `connect_to_compute` (wake). Параметры устойчивости: retry wake — 8 попыток, base 100 мс, экспонента 1.6; `wake_compute_lock` по умолчанию выключен (permits=0); `connect_compute_lock` — shards=64, permits=100, epoch=10m, timeout=10ms. Роутинг: SNI (`endpoint_sni`; libpq поддерживает SNI с PostgreSQL 14) и параметры подключения (`options=endpoint=…`, legacy `project=`) для клиентов без SNI. SCRAM channel binding терминируется на прокси (SCRAM-SHA-256-PLUS, changelog Neon от 06.12.2023); ключи к compute деривируются как `AuthKeys::ScramSha256` (StoredKey+ServerKey) — cleartext-пароль прокси не видит.

**Scale-to-zero (по `compute_tools/src/monitor.rs` и docs Neon).** Suspend наступает при одновременном выполнении: нет активности дольше окна (default 300 с; настраивается, −1 = never, максимум 86 400 с); нет активных WAL-senders (логическая репликация с подключённым subscriber'ом держит compute активным); не выполняется autovacuum. `idle-in-transaction` считается активностью. При suspend теряется session-state: temp-таблицы, prepared statements, advisory locks, LISTEN/NOTIFY, in-memory статистика. Scale-to-zero у Neon доступен для compute ≤ 16 CU; 1 CU = 1 vCPU + 4 GB RAM.

**LFC и prewarm.** Local File Cache (`pgxn/neon/file_cache.c`) — write-through дисковый кэш страниц, до ~75% RAM compute. HTTP-API compute_ctl поддерживает `/lfc/offload` и `/lfc/prewarm` (выгрузка/прогрев состояния кэша) — основа прогрева при claim из тёплого пула. Cold-start с пулами предсозданных compute по данным апстрима ≈0,6–0,75 с (блог «Cold starts just got hot»).

**compute_ctl.** `Endpoint::reconfigure()` шлёт `ConfigurationRequest` на HTTP-API compute (обновление `pageserver_connection_info` → GUC `neon.pageserver_connstring` без рестарта Postgres; in-flight getpage-запросы переотправляются reconnection-логикой расширения, `neon.max_reconnect_attempts`=60); `/terminate` — graceful останов с flush LSN; `apply_spec_sql` применяет роли/БД из спеки compute.

**Storage.** Коммит подтверждается кворумом safekeeper'ов (Paxos); pageservers материализуют страницы и грузят слои в S3; `remote_consistent_lsn` — граница, до которой WAL гарантированно в S3 и может усекаться на safekeeper'ах. Backpressure-GUC compute: `max_replication_write_lag`, `max_replication_flush_lag`, `max_replication_apply_lag` (историческая ненадёжность реализации — issue neondatabase/neon#1242; поведение проверяется на pinned-версии). Storage controller: desired/actual размещение в собственной PostgreSQL-БД (placement-БД), generation numbers против split-brain, заранее прогретые secondary locations. Авто-сплит: 4 шарда при 16 GB; `stripeSize` 256 MiB, неизменяем после сплита. Перф-улучшения 2025 (блог «Recent Storage Performance Improvements at Neon»): Zstd-сжатие WAL safekeeper→pageserver (−~70% трафика; в eu-central-1 исходящий трафик SK упал с ~250 до ~75 MB/s), шард-aware ingest (до −87,5% работы декодирования WAL на pageserver'ах, ~2× ingest для крупных шардированных тенантов).

**Onboarding существующих tenant'ов и scrubber.** Storage controller принимает существующие tenant'ы через attach с монотонным generation-номером (`location_config`; generation-номера выдаёт контроллер, pageserver валидирует их при доступе к S3 — устаревший attachment отсекается; re-attach защищён scope `generations_api`). Выделенного «import»-эндпоинта апстрим не документирует — onboarding существующих данных в S3 выполняется attach-with-generation по известным `tenant_id` (точные параметры — Прил. D.16). `storage_scrubber` сверяет содержимое S3 с авторитетом control plane; по умолчанию работает в режиме сверки (dry-run), удаление — только при явном флаге удаления; рекомендована пауза между обнаружением «сирот» и их удалением. Следствие для дизайна: любой компонент, считающий каталог авторитетом удаления, обязан переживать восстановление каталога из бэкапа без ложных удалений (§8.11).

**Дистрибуция компонентов Neon.** Публичные образы Neon на Docker Hub (`neondatabase/neon`, `neondatabase/compute-node-v*`) не обновляются с сентября 2025; разработка апстрима в исходниках продолжается. Следствие: «pinned-образ» реализуем только собственным build-pipeline'ом — CI собирает немодифицированный апстрим на зафиксированном коммите и публикует образы в собственный registry с digest-пиннингом; это же закрывает supply-chain (SBOM/подписи поверх собственной сборки, §10). Если апстрим возобновит публикацию образов, own-build остаётся предпочтительным каналом (контроль digest, воспроизводимость) — снижается лишь его срочность.

**Контракт notify-attach (storage controller → control plane), по `storage_controller/src/compute_hook.rs`.** Конфигурация: `--control-plane-url`, `--control-plane-jwt-token`. Вызов: `PUT {control_plane_url}/notify-attach`, Bearer-JWT, тело `NotifyAttachRequest { tenant_id, preferred_az?, stripe_size?, shards: [{node_id, shard_number}] }`; уведомление шлётся, когда известны все шарды. Семантика ответов: 2xx — применено; **429** — slow-down (ретрай ~5 с); **423 Locked** — занято (gate-lock): контроллер не ретраит в этой итерации, помечает `applied:false`; 502/503/504 — ретрай; 400/401/403 — фатально. Бэкофф: до 10 попыток, warn после 3; таймаут 10 с; параллелизм 32; идемпотентность по содержимому payload. Pull-fallback: опрос актуального placement раз в 30 с с джиттером.

**Пулеры.** PgBouncer: версия 1.24.0 (10.01.2025) добавила `max_user_client_connections` (#1137) и `max_db_client_connections` (#1138) — per-user/per-DB лимиты клиентских соединений, `client_idle_timeout`, user-level `query_timeout`/`reserve_pool_size`, и «RELOAD не рециклирует соединения при неизменном TLS-конфиге» (#1157); актуальная 1.25.2 (08.05.2026) закрывает CVE-2026-6664…6667; prepared statements в transaction mode — с 1.21; команды PAUSE/RESUME/RELOAD/RECONNECT; однопоточный, масштабируется multi-instance через `so_reuseport`. `auth_query` извлекает верификатор из `pg_authid` живой БД — несовместим со спящими compute. PgDog (AGPL-3.0, Rust, многопоточный, от автора PgCat): активная разработка, helm-chart; epic «Sharding 1.0» открыт (март 2026) — как шардер pre-1.0; как пулер — кандидат-provider. PgCat: стагнация с конца 2024 (последний релиз пулера v1.2.0; закреплённое обсуждение о «мёртвости» проекта; сообщество мигрирует на PgDog). Supavisor — опция с сильной мультитенантностью (BEAM-профиль, +~2 мс латентности, prepared statements только в session mode). Бенчмарк Tembo (единичное измерение): PgCat ~59K tps; PgBouncer пик 44K tps с деградацией до 25–30K за 75 соединений; Supavisor ~21,7K tps.

**SCRAM pass-through в PgBouncer (по docs/issues PgBouncer).** PgBouncer аутентифицирует **клиента** по stored SCRAM-секрету в `auth_file` (`auth_type = scram-sha-256`) — cleartext не нужен, живой Postgres не нужен. Для **серверного** логина из одного лишь stored-верификатора используется SCRAM pass-through: во время клиентского обмена PgBouncer извлекает client key и достраивает валидный proof серверу. Условия pass-through: (а) клиент аутентифицировался именно SCRAM (не md5/plain); (б) SCRAM-секрет в `auth_file` **идентичен** секрету в `pg_authid` сервера — те же salt и iterations, совпадения пароля недостаточно; (в) определение БД не задаёт forced user — иначе повреждение ключей (issue pgbouncer#1461). Channel binding на participating-пулере терминируется (как и на прокси). Следствие: verifier-identity-инвариант §5 — обязательное условие pooled-пути.

**Kubernetes.** In-place pod resize (KEP-1287): **GA в 1.35** (блог kubernetes.io от 19.12.2025). Семантика: condition `PodResizePending` с reason `Infeasible` (запрос превышает capacity узла; не переоценивается) или `Deferred` (сейчас невозможно; переоценивается; приоритет повторов: PriorityClass → QoS (Guaranteed раньше Burstable) → длительность ожидания). **Guaranteed-под на узле со static cpu/memory-manager policy → resize помечается Infeasible** (вне scope KEP). Уменьшение памяти разрешено с 1.35 (best-effort OOM-проверка). `resizePolicy` per-resource: `NotRequired` (default) | `RestartContainer`. Текущий релиз — **1.36 «Haru»** (22.04.2026; 70 enhancements: 18 Stable / 25 Beta / 25 Alpha; патч 1.36.1 от 13.05.2026); MutatingAdmissionPolicy — GA (v1) в 1.36; ValidatingAdmissionPolicy (CEL) — GA с 1.30; **1.37 ожидается 26.08.2026** (code freeze 22.07.2026). Поддерживаются 1.36/1.35/1.34; 1.33 уходит в EOL 28.06.2026; cgroup v2 обязателен с 1.35. Минимум для оператора — 1.34, рекомендуется ≥1.35.

**Координация, лидерство, fencing.** Дефолты leader election client-go: `leaseDuration` 15 с, `renewDeadline` 10 с, `retryPeriod` 2 с — takeover после смерти лидера занимает до ~`leaseDuration + retryPeriod` (≈15–17 с), при graceful release — быстрее. Fencing-токены (монотонный номер, проверяемый принимающей стороной) — стандартная защита от записей зависшего экс-лидера (Kleppmann «How to do distributed locking»; sequencers Chubby; ZooKeeper). PostgreSQL advisory locks — session-level: держатся до явного release или разрыва сессии, поэтому работают **только** на выделенных session-соединениях (через transaction-mode пулер — теряются). Перенос владения партициями без глобальной паузы — incremental cooperative rebalancing (Kafka KIP-429, CooperativeStickyAssignor): при изменении членства переназначаются только мигрирующие партиции, остальные продолжают обслуживаться без остановки.

**etcd/CRD при масштабе.** Квота backend etcd — 2 GiB по умолчанию (`--quota-backend-bytes`), рекомендуемый максимум 8 GiB; при превышении etcd поднимает alarm и переходит в режим только-чтение. Каждый установленный CRD-тип стоит ~3 MiB памяти API-сервера; стоимость LIST/watch пропорциональна объёму выдачи; высокочастотные status-апдейты раздувают MVCC-ревизии и watch fan-out. Crossplane задокументировал деградацию API-сервера вплоть до неотзывчивости при сотнях установленных CRD-типов и тысячах объектов (issue crossplane/crossplane#2895, «Consolidation of CRD Scaling Issues»). Вывод: каталог из 10⁴–10⁵ объектов со статус-апдейтом на каждый wake/suspend — за пределами разумного envelope etcd.

**LISTEN/NOTIFY при масштабе.** Коммит транзакции, содержащей `NOTIFY`, берёт глобальную блокировку очереди уведомлений — коммиты таких транзакций сериализуются; при многих писателях это коллапсирует пропускную способность всей БД (постмортем Recall.ai, 2025: серия инцидентов, вывод «не использовать LISTEN/NOTIFY при большом числе писателей»). Следствие: в control-plane-БД, где hot-path — gate-записи, NOTIFY допустим только как редкий сигнал без payload, не как несущий канал (§4.1).

**Старт пода и pre-pull образов.** При локально присутствующем образе старт типового пода — единицы секунд (scheduler ≪1 с в ненагруженном кластере + container start); image pull для образов в сотни МБ–ГБ — десятки секунд и доминирует cold-path. Паттерн: pre-pull DaemonSet'ом (или p2p-кэш реестра, напр. spegel) на всех узлах compute-пула — image pull исключается из критического пути пополнения тёплого пула. Реакция cluster-autoscaler на unschedulable — десятки секунд–минуты: balloon-поды дают мгновенный headroom, autoscaler пополняет его в фоне.

**Headroom-паттерны.** Overprovisioning через balloon-поды: pause-контейнеры с отрицательным PriorityClass резервируют capacity и вытесняются полезной нагрузкой мгновенно; их unschedulable-состояние триггерит cluster-autoscaler; число balloon'ов масштабируется cluster-proportional-autoscaler'ом пропорционально размеру пула.

**Референсы.** Rate-limit API облачного Neon: 700 запросов/мин на аккаунт, burst до 40 rps per route, 429 при превышении — ориентир для каталожного API. Aurora Serverless v2: resume до ~15 с (30+ с после паузы >24 ч), 1 ACU ≈ 2 GiB — подтверждение, что ключевая serverless-ценность достигается связкой scale-to-zero + быстрый wake, а плавный RAM-скейл вторичен.

---
## 3. Архитектура

### 3.1 Две плоскости
```
┌──────────────── RECONCILIATION PLANE (ленивая, level-triggered) ─────────────────┐
│  neon-operator (leader-elected):                                                  │
│   • реконсилеры инфраструктурных CRD (NeonCluster, *Set, *Fleet, ComputePool)     │
│   • оркестраторы саг: drain, upgrade, GC  (истина — placement-БД storctl)         │
│   • воркеры outbox каталога (истина — control-plane-БД)                           │
│   • scrubber CronJob, storage-version-migration Job (только инфра-CRD)            │
│  Падение оператора ⇒ трафик не затронут; саги возобновляются из источников истины │
└────────────────────────────────────────────────────────────────────────────────────┘
┌──────────────── RUNTIME PLANE (always-on, на пути данных, свои SLO) ──────────────┐
│  • proxy-флот (SNI + non-SNI роутинг, терминация SCRAM, auth-до-wake)             │
│  • подсистема аутентификации (хранилище верификаторов + project_info-кэш)         │
│  • gate-флот (шардированное single-writer-владение, DB-native лидерство,          │
│    per-shard epoch-fencing)                                                       │
│  • каталог-API (REST/gRPC, operations/outbox)                                     │
│  • pooler-флот: tiered, за PoolerProvider (вне жизненного цикла compute);         │
│    pooled-фронт терминирует TLS/SCRAM и инициирует wake                           │
│  • compute-config API (PUT /notify-attach → reconfigure compute_ctl)              │
│  • тёплый пул compute (claim + late-binding identity)                             │
│  • conversion-вебхук (HA + PDB; только инфра-CRD)                                 │
│  • storage controller (HA, ≥2) • pageservers • safekeepers • storage broker       │
└────────────────────────────────────────────────────────────────────────────────────┘
ВНЕШНЕЕ (BYO): S3-совместимое хранилище • PostgreSQL №1 (placement-БД storctl)
               • PostgreSQL №2 (control-plane-БД)
```
**Инвариант:** компонент находится в runtime plane тогда и только тогда, когда его недоступность видна клиентскому трафику или API-операциям. Неотъемлемая часть инварианта — **обязательные NetworkPolicy** (§6): трафик к compute разрешён только от прокси/пулер-флота и compute-config; без этого gate-логика обходится прямым подключением.

**Колокация БД №1 и №2.** Технически допустим один инстанс PostgreSQL с двумя базами, но это **схлопывает независимые домены отказа §8.2 и §8.3 в один**: отказ единственного инстанса одновременно блокирует и миграции шардов, и wake/аутентификацию. Оператор детектирует колокацию (совпадение host:port в DSN) и помечает её предупреждением в `status` NeonCluster; для production рекомендуются раздельные инстансы.

### 3.2 Граница API: инфраструктура в CRD, каталог в control-plane-БД

Сущности делятся по природе данных; граница проходит по кардинальности и частоте изменений:

| Класс | Сущности | Где живут | Почему |
|---|---|---|---|
| Инфраструктура | NeonCluster, PageserverSet, SafekeeperSet, RouterFleet, PoolerFleet, ComputePool, BackupPolicy | CRD/etcd | Единицы–десятки объектов на инсталляцию, меняются редко, управляются платформенной командой через GitOps |
| Продуктовый каталог | projects, branches, endpoints, databases, roles, credentials, quotas, operations, principals, usage/audit | control-plane-БД + REST/gRPC API | 10⁴–10⁵ объектов, создаются приложениями/CI динамически, статус меняется на каждый wake/suspend |
| Runtime-состояние | SCRAM-верификаторы, gate-leases (шарды), gate-state, routing state | control-plane-БД | Транзакционный hot-path аутентификации и wake; лидерство gate-шардов и их состояние — в одном домене отказа (§4.3) |
| Storage-операции | placement шардов, generations, прогресс миграций | placement-БД storage controller (апстрим) | Источник истины апстрима; саги оператора — деривация чтением |

Ключевое следствие: **control-plane-БД существует в каждой инсталляции независимо от размера** — без неё не работают аутентификация (§4.1) и gate-арбитраж (§4.3). Размещение каталога в ней не добавляет ни одного компонента: используется уже обязательный. Один источник истины на сущность; режим работы один.

Декларативное управление: инфраструктура — полностью GitOps (ArgoCD/Flux, sync-wave порядок PKI → вебхук → CRD). Каталог — через API/CLI. Для команд, желающих декларативности на малых объёмах, предусмотрен опциональный фасад пост-GA: тонкие CRD-клиенты API (паттерн claim: spec → идемпотентный upsert через API, status — readback). Фасад не является источником истины, не имеет собственных реконсилеров состояния и удаляется без потери данных.

### 3.3 CRD-дизайн (инфраструктура)
Группа `neon.<vendor>.dev`, версии `v1alpha1 → v1beta1 → v1`, camelCase, единый apiVersion на релиз, `status.conditions` + `observedGeneration`. CEL-валидация (ValidatingAdmissionPolicy, GA с 1.30) вместо admission-вебхуков; мутации в дизайне не требуются.

**`NeonCluster`** — корень storage plane и общих сервисов:
```yaml
spec:
  profile: lite                  # lite (default) | full
  images:                        # own-build из пина апстрима (§2)
    registry: registry.internal/neon    # собственный registry
    upstreamPin: "<commit-sha>"         # коммит апстрима; digest'ы образов валидируются матрицей совместимости
  objectStorage: { s3SecretRef: my-s3 }              # BYO
  controlPlane:
    databaseSecretRef: cp-dsn                        # BYO PostgreSQL №2 (каталог/auth/gate)
  storageController:
    databaseSecretRef: storctl-dsn                   # BYO PostgreSQL №1 (placement)
    replicas: 2                                      # HA «мозга», апстримный leadership/step-down
  gateFleet:
    replicas: 3                                      # ≥3; владение K шардами распределено по репликам
    shards: 256                                      # K; неизменяемо после установки
    heartbeatSeconds: 2
    leaseSeconds: 6
  defaults:                      # дефолтные наборы, материализуемые оператором
    pageservers: { replicas: 3, storageClass: nvme, nvme512: true }
    safekeepers: { replicas: 3, topologySpread: zone, s3OutageSurvivalSeconds: 3600 }
```

**`PageserverSet` / `SafekeeperSet`** — дополнительные гетерогенные пулы (опционально; дефолтные создаёт NeonCluster). SafekeeperSet несёт sizing-поля WAL-retention (§3.6).

**`RouterFleet`** — прокси-флот: `replicas`, SNI/non-SNI, параметры rate-limiter'ов и lock'ов (дефолты — апстримные, §2), параметры per-source-IP лимитера (§4.1).

**`PoolerFleet`** — пулер-флот: `tier: shared | dedicated`, `provider: PgBouncer | PgDog | Supavisor`, `instancesPerNode`, per-tenant лимиты (§5); pooled-фронт (SNI-суффикс, TLS-сертификаты) — §5.

**`ComputePool`** — тёплый пул compute:
```yaml
spec:
  clusterRef: my-cluster
  warmTarget:
    mode: auto                    # auto (default) | static
    static: { "0.25cu": 2, "1cu": 1, "4cu": 1 }   # используется при mode: static и как пол при auto
    ewmaWindowSeconds: 600        # окно оценки wake-rate для auto
    safetyFactor: 1.5
    max: { "0.25cu": 50, "1cu": 20, "4cu": 8 }    # потолок auto
  prepull: daemonSet              # daemonSet (default) | none — pre-pull образов compute на узлы пула
  maxIdleSeconds: 1800
  headroom:                       # резерв под in-place resize (§3.7)
    proportionalPercent: 15
    priorityClassName: neon-balloon   # отрицательный priority
```

**`BackupPolicy`** — расписания scrubber-сверок и бэкапов control-plane-БД (pg_dump/WAL — ответственность пользователя, оператор валидирует наличие политики). Восстановление control-plane-БД из бэкапа автоматически активирует restore-карантин GC (§8.11).

### 3.4 Каталог и data-plane API
REST/gRPC-сервис в runtime plane; источник истины — control-plane-БД. Примеры:
```
POST /v1/projects
  { "name": "app", "pgVersion": "17",
    "sharding": { "initialShardCount": "auto", "stripeSize": "256MiB" },
    "quota": { "maxLogicalBytes": "100Gi", "maxComputeSeconds": 1000000,
               "maxBranches": 50, "maxComputeCU": 16 } }

POST /v1/projects/{id}/branches
  { "name": "preview-123", "parent": "main", "parentLsn": null,
    "retention": "7d", "protected": false }

POST /v1/branches/{id}/endpoints
  { "mode": "primary",
    "scaling": { "minCU": 0.25, "maxCU": 4,
                 "scaleToZero": { "enabled": true, "afterSeconds": 300 } },
    "routing": { "directSessions": "terminate", "nonSNIRouting": true,
                 "pooled": true },
    "resize": { "memoryDecrease": "bestEffort" } }
```
Endpoint'ы: `mode: primary` (один на ветку, пишущий) | `readReplica` (несколько на ветку, по квоте) — read-only compute той же timeline без walproposer; auth-путь, gate-состояния, scale-to-zero и wake идентичны primary; NeonVM не требуется — доступны в обоих профилях. Ссылки на сущности (`parent` ветки и т.п.) принимают id либо имя, уникальное в скоупе родителя.

Долгие операции возвращают `operation_id` (**outbox-паттерн**: доменная запись и запись в `operations` создаются в одной транзакции; идемпотентные воркеры реконсилируют операции в инфраструктуру; статусы `running/finished/failed`; заголовок `Idempotency-Key`). Пагинация cursor-based. Rate-limit по образцу облачного Neon: 700 запросов/мин на principal, burst 40 rps per route, 429 при превышении. Авторизация — principals (API-keys/JWT) + project-ACL; audit-лог в control-plane-БД. CLI поверх API. `stripeSize` immutable после сплита (валидация на API).

### 3.5 Контроллеры и саги
Один manager, leader election, server-side apply, финализаторы с детерминированным teardown, строго level-triggered: инфра-ресурсы создаются в любом порядке, зависимые висят с condition `Waiting`. Критичные операции (PKI, секреты) — первыми в reconcile. Долгие операции — саги: прогресс drain/upgrade/GC **выводится из placement-БД storage controller**, прогресс каталожных операций — из outbox; `status` CRD — производный реконструируемый кэш (restore через Velero ничего не теряет). План rolling-апгрейда детерминированно вычисляется каждый раз из spec + фактического состояния, а не запоминается.

### 3.6 Storage plane
Pageservers — StatefulSet на NVMe (512-byte sector); safekeepers — StatefulSet с кворумом ≥3 и зонным spread; storage broker — Deployment; storage controller — Deployment `replicas ≥ 2` + внешняя placement-БД. Образы — собственной сборки из пина апстрима (§2), pinned по digest; матрица совместимости валидируется CEL-политикой. Шардинг — апстримный авто-сплит (4 шарда при 16 GB); secondary locations всегда прогреты заранее (условие SLO миграции). Анти-noisy-neighbor: шард-aware placement по heatmap'ам; квоты проекта — технический предел.

**Sizing дисков safekeeper (отсечка каскада при отказе S3):**
```
disk_per_safekeeper ≥ peak_write_rate × s3OutageSurvivalSeconds × safety_factor
```
Дефолты: выживание 3600 с, safety_factor 1.5. Пример: 10 MB/s × 3600 × 1.5 = 54 GB. Оператор вычисляет и валидирует размер PVC из спеки; backpressure-GUC compute (`max_replication_flush_lag` и связанные) выставляются так, чтобы управляемый write-stop наступал при ~80% диска, а не при 100% (поведение GUC проверяется на pinned-версии — история issue #1242).

### 3.7 Compute plane: профили `lite` (default) и `full`

| Возможность | `lite` (default) | `full` (NeonVM) |
|---|---|---|
| Scale-to-zero + wake-on-connect | да | да |
| Cold-start (тёплый пул) | ≈0,6–0,75 с цель | сотни мс |
| Live-resize CPU | да (in-place, GA в K8s 1.35) | да |
| Память вверх без рестарта | **да — при наличии headroom**; иначе Deferred-ожидание → fallback `RestartContainer`/reschedule под PDB | да |
| Память вниз без рестарта | best-effort (OOM-проверка не гарантирует) | да (virtio-mem/memorySlots) |
| Плавный авто-скейл RAM | нет | да (agent ~5 с / vm-monitor ~100 мс) |
| Live-миграция compute | нет | да (~100 мс типично) |
| QoS compute-подов | Burstable (не Guaranteed: на узлах со static cpu/memory policy resize → Infeasible) | VM-managed |
| Требования платформы | managed K8s ≥1.34 (реком. ≥1.35) | bare-metal/KVM-узлы, x86-64 |

**Headroom-политика `lite`:** balloon-поды (pause-контейнеры с отрицательным PriorityClass) резервируют на каждом узле compute-пула долю capacity (`headroom.proportionalPercent`, default 15%); при resize-up реальный compute вытесняет balloon мгновенно; вытесненный balloon становится unschedulable и триггерит cluster-autoscaler; число balloon'ов поддерживает cluster-proportional-autoscaler. Compute-узлы не должны использовать static cpu/memory-manager policy. Обратная сторона Burstable: под memory pressure узла такие поды вытесняются раньше Guaranteed; митигируется тем же headroom'ом (узел не упаковывается до предела) и дисциплиной requests ≈ типичному потреблению compute.

**Тёплый пул:** claim «пустого» compute → инжект спеки через reconfigure compute_ctl → **late-binding identity** (тенантный JWT для pageserver-auth, label-селекторные NetworkPolicy применяются при claim) → LFC-prewarm (`/lfc/prewarm`). **Claimed compute никогда не возвращается в пул** — LFC содержит страницы тенанта на диске, переиспользование означало бы межтенантную утечку; после suspend под уничтожается. Recycle непривязанных по `maxIdleSeconds`. Graceful fallback на on-demand при пустом пуле.

**Sizing тёплого пула.** Пул односторонний: каждый wake безвозвратно потребляет тёплый под, поэтому требуемая скорость пополнения равна скорости wake. Размер на класс CU:
```
warm_target(size) ≥ peak_wake_rate(size) × replenish_time_p99 × safety_factor
```
Дефолт `safety_factor` 1.5. `replenish_time` декомпозируется: латентность scheduler'а + image pull (**≈0 при `prepull: daemonSet`** — образ уже на узле) + старт контейнера + готовность compute_ctl + регистрация в пуле; целевой p99 пополнения при pre-pull — единицы секунд. Прибытия wake в первом приближении пуассоновские: буфер на всплески ≈ `λ·T + c·√(λ·T)` (резерв в духе M/M/∞), что покрывается фактором 1.5 на типовых λ; пиковые шторма (одновременный CI-прогон) ловятся очередью wake на прокси/пулере и wake-rate-limit'ами. Пример: 5 wake/с класса 0.25cu при replenish p99 = 4 с → `warm_target ≥ 5 × 4 × 1.5 = 30`. При `warmTarget.mode: auto` оператор поддерживает target = EWMA(wake_rate, окно `ewmaWindowSeconds`) × замеренный replenish_p99 × `safetyFactor`, в границах [static, max]. Алерты: **прогноз до исчерпания** `warm_avail / wake_rate_ewma` — WARN < 5×replenish_p99, CRIT < 2×replenish_p99; давление IP-аллокации (эксплуатационный урок апстрима: держать запас IP-подсетей).

**Пол стоимости (TCO floor).** Always-on составляющая инсталляции не зависит от числа спящих endpoint'ов: pageservers ×3 (NVMe), safekeepers ×3 (диски по формуле §3.6), storage controller ×2, storage broker, прокси-флот ≥2, gate-флот ≥3, каталог-API ≥2, compute-config ≥2, conversion-вебхук ×2, пулер-флот ≥2 узлов, тёплый пул (минимум по `static`), balloon-headroom 15% узлов compute-пула, плюс две BYO PostgreSQL. Грубый ориентир минимальной production-инсталляции — ~25–35 vCPU / ~90–130 GB RAM **до первого пользовательского compute**. Честное следствие: при единицах постоянно активных БД суммарная стоимость выше, чем у обычного always-on PostgreSQL или compute с флагом `alwaysOn`; экономика scale-to-zero раскрывается от десятков тенантов с неравномерной/idle-доминирующей нагрузкой (CI, preview-окружения, dev-ветки). Это фиксируется в публичной документации как условие применимости, а не мелкий шрифт.

### 3.8 Runtime plane
**Прокси-флот** — на базе апстрим-прокси Neon: несколько реплик за L4-балансером; SNI + non-SNI роутинг; терминация SCRAM channel binding; mTLS до compute; апстримные rate-limiter'ы/lock'и (§2) плюс per-source-IP лимитер первым слоем (§4.1). `directRouting` — escape hatch для end-to-end channel binding ценой отказа от wake-on-connect (подразумевает `alwaysOn`).
**Pooled-фронт** — pooled-endpoint'ы публикуются отдельным SNI-именем (суффикс `-pooler`) и ведут на listener пулер-флота напрямую: client → pooler → compute, прокси на pooled-пути нет. Пулер терминирует TLS и клиентский SCRAM по `auth_file` и инициирует wake только после успешной аутентификации — auth-до-wake-инвариант действует на обоих фронтах. Полный контракт pooled-пути — §5.
**Подсистема аутентификации** — §4.1–4.2. **Gate-флот** — §4.3. **Каталог-API** — §3.4.
**Compute-config API** — маленький always-on сервис, цель `control_plane_url` storage controller'а: принимает notify-attach (контракт §2), транслирует в reconfigure compute_ctl и перенастройку маршрутов прокси/пулера; отвечает 423, пока endpoint захвачен сагой/gate; перед переключением таргета дожидается готовности secondary; push primary, pull fallback 30 с; ответ compute `refresh-configuration-pending` трактуется как успех. Параллельный путь `notify-safekeepers` (смена generation/состава safekeeper'ов) обслуживается тем же сервисом — контракт E.2; MVP-оператор его уже реализует.
**Conversion-вебхук** — отдельный HA-деплой (≥2 + PDB) вне процесса оператора; обслуживает только малочисленные инфраструктурные CRD; короткие окна конверсии через немедленную storage version migration; `None`-conversion где возможно.

### 3.9 Жизненный цикл suspend/wake (контракт сессий)
**Гарантируется:** активный запрос никогда не прерывается suspend'ом; `idle-in-transaction` = активность; активный walsender логической репликации (`application_name != 'walproposer'`) автоматически даёт alwaysOn-поведение; autovacuum — внутренняя активность. **Не переживают suspend:** temp-таблицы, prepared statements, advisory locks, LISTEN/NOTIFY, session-GUC, in-memory статистика — для зависимых приложений флаг `alwaysOn`.

**Семантика `directSessions` (честная).** Ни ванильный Postgres, ни compute_ctl апстрима не предоставляют statement-admission-барьер внутри живой сессии (механизма «отклонять следующие statements, не закрывая сессию» не существует; см. §12). Поэтому:
- `terminate` (default): на шаге 2 idle прямые сессии закрываются `pg_terminate_backend` с SQLSTATE 57P01 (admin_shutdown — ретраябельно для драйверов); активные дорабатывают (шаг 3) и закрываются следующим проходом по достижении idle.
- `block`: прямые сессии не трогаются вовсе; новые подключения невозможны (шаг 1). Suspend происходит только когда клиент сам закрыл все прямые сессии; для приложений с постоянными прямыми подключениями режим фактически эквивалентен `alwaysOn` — это документированное свойство, не дефект.
- Pooled-сессии: настоящий admission-барьер существует на пулере — `PAUSE` per-database: клиентские соединения живут, новые statements ждут в пулере, server-соединения дренируются.

**Suspend-конвейер (порядок устраняет гонку «проверка→останов»):**
1. **Закрытие ingress.** Шард-владелец gate переводит endpoint в `suspending` (fenced-запись, §4.3); прокси и пулеры прекращают принимать новые подключения к endpoint'у (новым — gate-lock/очередь wake); NetworkPolicy исключает иные пути к compute.
2. **Admission-барьер.** Пулеры — `PAUSE` per-database. Прямые сессии — по `directSessions` (см. выше).
3. **Дренаж** активных запросов — без прерывания.
4. **Финальная проверка под действующим барьером:** **ноль клиентских сессий на compute** (в `terminate` достигается циклом «закрыть idle → проверить»; в `block` — только добровольным закрытием), нет активных запросов, нет WAL-senders, не идёт autovacuum (условия апстрима).
5. **`/terminate`** (flush LSN); gate → `suspended`.

Гонка «проверка→останов» закрыта конструктивно: `/terminate` выполняется только при нуле клиентских сессий и действующем барьере — в окне между проверкой и остановом не существует ни одной сессии, способной начать запрос, и ни одного пути создать новую (ingress закрыт, пулеры на PAUSE, NetworkPolicy ограничивает источники). Любая активность на шагах 2–4 отменяет конвейер (gate → `active`, барьер снимается); level-triggered повтор по idle-таймеру.

**Wake-конвейер:** успешная аутентификация (§4.1 на прокси или §5 на пулере) → gate `suspended → waking` (fenced; per-endpoint wake-rate-limit: burst 5, sustained 1/с) → claim из тёплого пула → инжект спеки → identity → prewarm → обновление routing_state → `active`; ожидающие клиенты получают соединение. Цель p99 < 1,5 с.

Наблюдаемость: `suspendBlockedReason: ActiveQuery | OpenTransaction | ActiveReplication | DirectSessionsPolicy | QuotaSuspended`; `ignoreApplications` влияет только на idle-таймер и никогда не отменяет финальную проверку; `idle_in_transaction_session_timeout` выставляется по умолчанию (конфигурируемо).

---

## 4. Подсистема аутентификации и gate

### 4.1 Auth-до-wake
Поток на прокси (повторяет модель апстрима, §2):
```
per-source-IP лимит → access-control (IP/VPC) → per-endpoint rate-limit
  → верификатор из control-plane-БД (кэш project_info, TTL 60 с + инвалидация, см. ниже)
  → SCRAM-обмен локально
  → УСПЕХ → wake/connect        → ОТКАЗ/нет верификатора → ошибка БЕЗ wake
```
**Хранилище:** таблица `role_secrets(endpoint_id, role_name)` → stored SCRAM-верификатор (salt, iterations, StoredKey, ServerKey; формат `pg_authid`: `SCRAM-SHA-256$<iter>:<salt>$<StoredKey>:<ServerKey>`), `valid_until`, `version` (монотонная, для инвалидации кэшей). Cleartext не хранится никогда; деривация ключей к compute — `AuthKeys::ScramSha256`.

**Инвалидация кэша project_info.** Несущий механизм — **poll по version-колонкам**: прокси/пулеры раз в 1–5 с выполняют дешёвый индексный `SELECT ... WHERE version > :last_seen` по горячим таблицам (`role_secrets`, `routing_state`) и точечно сбрасывают записи кэша; TTL 60 с остаётся верхней границей устаревания. `LISTEN/NOTIFY` допускается **только** как опциональный редкий сигнал «проснись и опроси» без payload — коммит транзакции с NOTIFY сериализуется глобальной блокировкой очереди (§2, постмортем Recall.ai), что недопустимо как несущий канал в БД, где hot-path — gate-записи; polling-fallback обязателен и при включённом сигнале.

**Синхронизация (двунаправленная):**
- *API → Postgres:* создание/изменение роли через каталог → инжект в спеку compute (reconfigure; апстрим-механика `apply_spec_sql`). Источник истины — control-plane-БД. Инжектится **тот же** stored-верификатор (не пароль) — это основа verifier-identity-инварианта §5.
- *Postgres → API* (SQL-инициированные `ALTER ROLE ... PASSWORD`): при `storePasswords: true` (флаг проекта) compute-сторона публикует верификаторы из `pg_authid` в control-plane-БД; точный механизм фиксируется на M0 (Приложение F). При `storePasswords: false` SQL-изменённые пароли через прокси и pooled-фронт не работают — документированное ограничение; пароли менять через API.

JWT-backend (`accept_jwts`, паттерн `pg_session_jwt`) — дополнительный путь аутентификации, не замена SCRAM для legacy-клиентов.

**Защита wake-пути (слоями, в порядке применения):**
1. **Per-source-IP лимитер** — token bucket на IP с экспоненциальным пенальти за провалы аутентификации; раздельные бюджеты для failed- и successful-попыток. Стоит **до** endpoint-keyed bucket'а: спрей чужого SNI с мусорными паролями истощает бюджет IP атакующего, а не auth-бюджет endpoint'а жертвы (per-endpoint лимит, стоящий первым, сам по себе — вектор targeted-DoS на именованный endpoint).
2. IP-allowlist endpoint'а (`get_endpoint_access_control`) — при заданном списке имеет приоритет: попытки вне списка отбрасываются до любых бюджетов endpoint'а.
3. Per-endpoint rate-limiter (многооконный bucket, апстрим-модель) — второй слой.
4. Wake-rate-limit в gate (burst 5, sustained 1/с per endpoint) + `connect_compute_lock`.
Неаутентифицированный трафик не достигает wake — DoS-амплификация «разбуди чужой endpoint TCP-коннектом» исключена конструктивно.

### 4.2 Деградация при недоступности control-plane-БД
Активные соединения живут (после установления путь данных от неё не зависит). Новые аутентификации: cache-hit — успех; cache-miss — отказ. Wake блокируется → клиенту 429/ретрай с backoff. Suspend'ы приостанавливаются (endpoint'ы остаются активными — безопасная деградация ценой ресурсов; алерт). Gate-реплики, не способные писать heartbeat, добровольно слагают владение шардами (§4.3) — «лидер без БД» невозможен по построению. Полная матрица — §8.

### 4.3 Gate-флот: шардированное single-writer-владение с fencing
Состояния endpoint'а: `active | suspending | suspended | waking`. Инвариант single-writer сохраняется **per endpoint**, но владение распределено: пространство endpoint'ов партиционируется consistent hashing'ом на `K` шардов (default 256; `endpoint_id → shard_id`), шарды распределяются по `N ≥ 3` репликам gate-флота.

**Лидерство шарда — DB-native, в той же control-plane-БД, что и состояние.** Истина владения — lease-строка; advisory lock — лишь fast-path против thundering herd:
```sql
-- членство и владение
gate_shard_lease(shard_id PK, owner_id, epoch bigint, heartbeat_seq bigint, expires_at)
gate_state(endpoint_id PK, shard_id, state, epoch, updated_at)
```
- **Захват шарда** (на выделенном session-соединении, мимо transaction-пулера — advisory locks привязаны к сессии, §2): `pg_try_advisory_lock(GATE_CLASSID, shard_id)` как подсказка, затем атомарный CAS:
```sql
UPDATE gate_shard_lease
   SET owner_id = :me, epoch = epoch + 1, expires_at = now() + :lease
 WHERE shard_id = :s AND (expires_at < now() OR owner_id = :me)
RETURNING epoch;
```
- **Heartbeat** (батч раз в `heartbeatSeconds` = 2 с, lease 6 с): `UPDATE gate_shard_lease SET heartbeat_seq = heartbeat_seq + 1, expires_at = now() + :lease WHERE shard_id = ANY(:my_shards) AND owner_id = :me`. Если затронуто меньше строк, чем владеемых шардов, — потерянные шарды немедленно release (unlock + остановка записей по ним). **Лидерство действительно только при свежем успешном heartbeat (≤ heartbeatSeconds назад)** — реплика, потерявшая связь с control-plane-БД, перестаёт быть владельцем и по собственной логике, и по lease: домены отказа лидерства и состояния совмещены, «лидер без БД» исключён.
- **Fenced-запись состояния** — линеаризуется через lease-строку шарда в одной транзакции:
```sql
BEGIN;
SELECT 1 FROM gate_shard_lease
 WHERE shard_id = :s AND owner_id = :me AND epoch = :my_epoch FOR SHARE;
UPDATE gate_state SET state = :state, epoch = :my_epoch
 WHERE endpoint_id = :e AND epoch <= :my_epoch;
COMMIT;
```
`FOR SHARE` на lease-строке конфликтует с её захватом (UPDATE), поэтому зависший экс-владелец (GC-пауза, partition) после перехвата шарда не может зафиксировать ни одной записи: его `epoch` уже не равен значению в lease-строке. Per-row сравнения `epoch <= :my_epoch` недостаточно само по себе — валидность токена проверяется против актуального максимума в той же транзакции.

**Ребалансировка — кооперативная (паттерн Kafka KIP-429).** Членство реплик — таблица `gate_members` с heartbeat'ом; целевое распределение — HRW/consistent hash по живым членам. При изменении членства переназначаются **только** шарды, чей целевой владелец изменился; остальные обслуживаются без паузы. Плановый деплой/SIGTERM — graceful drain: реплика дожидается завершения in-flight переходов, освобождает шарды (unlock + `expires_at = now()`), новый владелец подхватывает немедленно — пауза ≈ 0. `K` фиксирован при установке: смена числа шардов — переразметка всего пространства endpoint'ов, выполняется только как плановая операция с полным дренажом флота по runbook'у; дефолт 256 выбран с запасом для 10⁵ endpoint'ов.

**Бюджет failover против wake SLO p99 1,5 с.** Crash реплики → TCP-разрыв → session-соединение закрыто → advisory locks освобождены немедленно, lease-строки берутся соседями при ближайшем тике sweep'а (≤1 с): пауза wake ~1–2 с **только для шардов погибшей реплики** (≈1/N флота). Худший zombie-кейс (узел завис без RST): захват по `expires_at < now()` через lease 6 с; на CP-БД для gate-сессий выставляются агрессивные `tcp_keepalives_*` (суммарно ≤ lease). Сравнение: единый глобальный владелец на Kubernetes Lease (дефолты client-go: leaseDuration 15 с + retryPeriod 2 с) давал бы до ~15–20 с **cluster-wide** паузы wake на каждый failover и каждый деплой — несовместимо с SLO (§12).

**Restore-детекция как побочный продукт.** `heartbeat_seq` монотонен; gate-реплики кэшируют последний виденный seq per shard. Если после реконнекта БД вернула seq меньше виденного — произошло восстановление БД из бэкапа: фиксируется `restore_marker`, активируется карантин GC (§8.11).

Прокси- и пулер-реплики — stateless-читатели `gate_state`/`routing_state`. Интеграция с notify-attach: пока endpoint захвачен сагой/gate, compute-config отвечает storage controller'у `423 Locked`.

### 4.4 Ёмкость и эксплуатация control-plane-БД
Control-plane-БД — самый критичный компонент инсталляции; её профиль нагрузки оценивается заранее, а не постфактум.

**Модель нагрузки (ориентир 10⁵ endpoint'ов, ~2×10⁴ одновременно активных):**
- *Чтения верификаторов:* только cache-miss при TTL 60 с → верхняя оценка `активные/TTL` ≈ 330 select/с по PK — тривиально для среднего инстанса; cache-hit (p99 < 10 мс) БД не касается.
- *Записи gate_state:* wake+suspend rate; шторм 100 wake/с → ~200 строчных UPDATE/с + столько же переходов конвейеров — рядовой OLTP. `fillfactor` < 100 на `gate_state` под HOT-апдейты.
- *Heartbeat шардов:* батч на реплику → `N × (1/heartbeatSeconds)` ≈ 1–2 statement/с на весь флот.
- *Outbox/operations/audit:* ограничены каталожным API (700 req/мин на principal) — десятки insert/с на инсталляцию.
- *Poll инвалидации:* `(реплики прокси + пулер-инстансы) × (1/период)` индексных select'ов — единицы–десятки в секунду.

Вывод: узкое место не QPS, а **p99 латентность** простых select/update под чужой нагрузкой (бюджеты §7: auth cache-miss p99 < 100 мс, fenced-запись — миллисекунды). Отсюда требования: выделенные ресурсы инстанса, `synchronous_commit = on`, мониторинг p99 по классам запросов.

**Connection-бюджет.** Перед control-plane-БД ставится PgBouncer (transaction mode) для всех компонентов, **кроме** выделенных session-соединений gate-реплик под advisory locks (N×1, мимо пулера) и сессий poll-инвалидации при использовании LISTEN-сигнала. Ориентиры: прокси ×2–4 conn на реплику, пулер-инстансы ×1–2, каталог-API pool ≤20, compute-config ≤5, воркеры оператора ≤10 → бюджет server-соединений ≤ ~100–200 при сотнях клиентских.

**Рост и партиционирование.** `operations` и `audit` — месячные range-партиции по `created_at`; retention по умолчанию: operations 90 дней, audit 365 дней (конфигурируемо в BackupPolicy); detach+drop старых партиций — фоновый крон. `gate_state`, `role_secrets`, каталог — обычные таблицы с PK-индексами; рост каталога линеен числу веток/endpoint'ов (10⁵ строк — мегабайты, не проблема). Деградация LIST-латентности каталога лечится индексами/партиционированием, не возвратом в CRD (Прил. G).

---

## 5. Пулер-флот (tiered) и pooled-путь данных

Пулер вынесен из жизненного цикла compute: переживает suspend, держит клиентов, инициирует wake; `PAUSE/RESUME` — для suspend-drain, `RECONNECT` — для wake-rerouting. Провайдер — за абстракцией `PoolerProvider`.

**Топология pooled-пути.** Pooled-endpoint'ы — отдельное SNI-имя (`<endpoint>-pooler.<домен>`) и/или отдельный порт, ведущие на listener пулер-флота: **client → pooler → compute**, прокси-флот на pooled-пути отсутствует. Пулер терминирует TLS и клиентский SCRAM; channel binding на pooled-пути терминируется пулером (аналогично прокси на direct-пути). Direct- и pooled-фронты используют общие `role_secrets`, gate и rate-limit'ы.

**Контракт pooled-соединения (PgBouncer):**
1. *Клиентская аутентификация:* `auth_type = scram-sha-256`, stored-верификатор из `auth_file`, который генерируется из `role_secrets` (**не** `auth_query` — тот требует живую БД и ломает auth-до-wake). Аутентификация проходит **до** какого-либо обращения к gate/compute.
2. *Wake:* при успехе и состоянии endpoint'а `suspended` пулер вызывает gate-API wake (тот же per-endpoint wake-rate-limit: burst 5, sustained 1/с; per-source-IP лимит применяется на listener'е пулера до SCRAM) и удерживает клиента до `active`; `RECONNECT` перенаправляет server-пулы на новый адрес compute.
3. *Серверная аутентификация к compute:* **SCRAM pass-through** (§2) — PgBouncer достраивает server-side SCRAM из client key, полученного при клиентском обмене, и stored-секрета. Жёсткие условия: клиент пришёл по SCRAM; в определении БД нет forced user (issue #1461); SCRAM-секрет в `auth_file` **идентичен** секрету в `pg_authid` compute (те же salt+iterations).
4. *Suspend:* `PAUSE` per-database — единственный настоящий admission-барьер для клиентских сессий (§3.9); server-соединения дренируются, клиентские живут.

**Verifier-identity-инвариант (обязательный для pooled-пути):** один и тот же stored SCRAM-верификатор присутствует в трёх местах — `role_secrets` (источник истины) ↔ `auth_file` пулера (генерация + инкрементальный per-shard RELOAD) ↔ `pg_authid` compute (инжект тем же верификатором через `apply_spec_sql`; SQL-изменённые пароли возвращаются в `role_secrets` через `storePasswords`, §4.1). Нарушение инварианта ломает pass-through: клиент аутентифицируется у пулера, но server-логин падает. Ротация пароля через API: транзакционное обновление `role_secrets.version` → regen `auth_file` затронутого инстанса (RELOAD; TLS-соединения при неизменном TLS-конфиге не рециклируются, #1157) → reconfigure compute; существующие server-соединения доживают, новые идут по новому верификатору. E2e-тест инварианта под ротацией — Прил. D.11.

**Tier shared (default, мелкие тенанты):** N инстансов PgBouncer на узел (`so_reuseport`); endpoint'ы распределяются по инстансам **consistent hashing'ом** — создание/wake/move endpoint'а затрагивает один инстанс, а не весь флот (инкрементальный RELOAD). Per-tenant отсечки: `max_db_client_connections`, `default_pool_size`, `reserve_pool_size`; cgroup-лимиты CPU/memory на инстанс.

**Tier dedicated (крупные/платные тенанты, по квоте или флагу проекта):** отдельные поды на тенанта — изоляция blast radius и CPU. Provider: PgBouncer multi-instance или PgDog (многопоточность, runtime-reconfig). Supavisor — опция. Внутри dedicated-пулера alwaysOn-тенанта допустим `auth_query` (живая БД гарантирована) — но не как default.

Scoring топологий — Приложение B. Триггер пересмотра провайдера-default: PgDog 1.0 (production-ready шардинг) либо возобновление PgCat.

---

## 6. Безопасность и мультитенантность

**RBAC.** Kubernetes RBAC — для инфраструктурных CRD (платформенная команда). Каталог — principals (API-keys/JWT) + project-ACL; повышенные права — только у оператора, conversion-вебхука и runtime-сервисов по минимуму.
**NetworkPolicy — обязательная часть инварианта §3.1.** Трафик к compute разрешён только от прокси/пулер-флота и compute-config; политики генерирует оператор; тенантные правила применяются при claim (late-binding); отключение — явный opt-out с предупреждением в статусе.
**PodSecurity.** Профиль `restricted` везде, где позволяет апстрим; compute в `full` — документированные исключения для KVM.
**Секреты.** Все DSN/креды — через `secretRef`; верификаторы — только stored SCRAM, без cleartext; `auth_file` пулеров монтируется из секретов, генерируемых из `role_secrets` (verifier-identity, §5); S3 — короткоживущие STS-токены.
**Per-tenant S3-изоляция.** STS `AssumeRoleWithWebIdentity` по K8s SA JWT (IRSA на AWS; MinIO on-prem) с policy-переменными по префиксу тенанта; привязка к стабильному claim (`sub`/`preferred_username`), не к ротируемому `aws:userid`.
**Квоты.** Бюджеты проекта в каталоге (превышение → `QuotaSuspended`); rate-limit каталожного API; token-bucket на создание веток; wake-rate-limit per-endpoint; per-source-IP лимиты на прокси и pooled-listener'е (§4.1); CEL-политики на инфра-CRD. mTLS+JWT между компонентами; JWT-scope `scrubber`/`admin` для scrubber.
**Audit.** Все мутации каталога, события quota-suspend и события restore-карантина (§8.11) — в audit-лог control-plane-БД.

---

## 7. SLO и наблюдаемость

| Метрика | Цель | Условия |
|---|---|---|
| Cold-start, `lite` (тёплый пул) | p50 ≤ 0,75 с; p99 ≤ 2 с | `warm_target` по формуле §3.7 соблюдён; LFC-prewarm |
| Cold-start, `full` | p50 ≤ 0,5 с | NeonVM |
| Аутентификация (cache-hit) | p99 < 10 мс | project_info-кэш |
| Аутентификация (cache-miss) | p99 < 100 мс | control-plane-БД доступна |
| Wake целиком (gate + claim + connect) | p99 < 1,5 с | — |
| Пауза wake при failover gate-шарда | ≤ 3 с (zombie-кейс ≤ 6 с), затронуто ≈1/N флота | crash/partition реплики; плановый drain — ≈0 |
| Реконфигурация шарда | p50 < 500 мс, p99 < 3 с, без разрыва соединений и рестарта compute | secondary прогрет |
| In-place resize-up без рестарта | > 99% запросов | headroom включён |
| Добавленная латентность пулера | ≤ 1–2 мс | PgBouncer |
| Добавленная латентность прокси | единицы мс | — |
| Доступность активных соединений | 99,95% | — |

Алерты: прогноз исчерпания тёплого пула `warm_avail / wake_rate_ewma` (WARN < 5×replenish_p99, CRIT < 2×); давление IP-аллокации; **время до заполнения дисков safekeeper** (WARN < 30 мин, CRIT < 10 мин или диск > 85%; метрика `(capacity − wal_size) / write_rate`); рост 423/429 на notify-attach; failover gate-шардов и **шарды без владельца дольше lease**; lag heartbeat gate-реплик к control-plane-БД; p99 латентности control-plane-БД по классам запросов (§4.4); **активный restore-карантин** (§8.11); доля Deferred-resize; лаг GC/scrubber; endpoint'ы, застрявшие в `waking`; недоступность conversion-вебхука. Трейсинг саг и операций каталога.

---

## 8. Анализ отказов

1. **Смерть реплики gate-флота** — TCP-разрыв освобождает её session-соединение: lease-строки осиротевших шардов перехватываются соседями при ближайшем sweep-тике (пауза wake ~1–2 с, только затронутые шарды ≈1/N); zombie-кейс ограничен lease 6 с + `tcp_keepalives_*`. Fenced-записи экс-владельца отклоняются проверкой lease-строки в транзакции (§4.3); прокси/пулер-реплики продолжают читать; застрявшие `waking` добиваются таймаутом. Плановый деплой — graceful drain, пауза ≈ 0.
2. **Недоступна placement-БД (storctl)** — блокируются миграции шардов и новые timeline-операции; существующие attachments живы; **wake и аутентификация работают** (их состояние в control-plane-БД); `Degraded`. При колокации с control-plane-БД (§3.1) этот режим сливается с §8.3 — отсюда предупреждение в статусе.
3. **Недоступна control-plane-БД** — активные соединения живут; новые аутентификации по кэшу (cache-miss — отказ); wake блокируется (429 + backoff); suspend'ы приостанавливаются; gate-реплики слагают владение (heartbeat не пишется — «лидер без БД» исключён); `Degraded`. HA БД — ответственность пользователя; состояние реконструируется после восстановления; восстановление **из бэкапа** — отдельный режим §8.11.
4. **Отказ S3 (краткий)** — коммиты продолжаются (WAL в safekeepers), холодные страницы недоступны; `Degraded`.
5. **Отказ S3 (длительный) — каскад и отсечка.** `remote_consistent_lsn` не продвигается → WAL копится на safekeeper'ах → при ~80% диска backpressure даёт управляемый write-stop (не crash). Отсечка: sizing-формула §3.6 (по умолчанию диск рассчитан на ≥1 ч отказа), алерты time-to-full, GC приостановлен, `storage_scrubber` ничего не удаляет автоматически. S3 versioning+lifecycle рекомендованы.
6. **Conversion-вебхук недоступен** — страдают только API-операции над малочисленными инфра-CRD; каталог-API и трафик не затронуты. Митигировано HA+PDB.
7. **Падение оператора** — runtime plane не затронут; саги возобновляются из placement-БД и outbox.
8. **Шторм cold-start** — тёплый пул, отразмеренный по формуле §3.7 (авторазмер по EWMA) + очередь на прокси/пулере + wake-rate-limit; алерты прогноза исчерпания и IP (урок апстрима: запас IP-подсетей).
9. **Split-brain safekeeper'ов** — исключён кворумом/Paxos и generation'ами; оператор не выводит больше, чем кворум-минус-один, за раз.
10. **Двойной primary compute** — suspend-барьер + кворумная запись через единственный walproposer: второй primary не получает кворум.
11. **Control-plane-БД восстановлена из бэкапа (стейл-каталог, T−Δ).** Каталог — авторитет удаления для GC/scrubber; откат каталога на Δ назад создаёт два класса риска: (а) ветки/endpoint'ы, созданные в Δ, существуют в storage, но «неизвестны» каталогу — выглядят сиротами; (б) удалённые в Δ — «воскресли» в каталоге. Защита:
    - *Детекция:* монотонные последовательности (`heartbeat_seq` gate-шардов, id outbox) пошли назад относительно кэшей живых компонентов → автоматическая запись `restore_marker(restore_epoch, detected_at)`; статус `Degraded`, алерт.
    - *Карантин (default 24 ч, конфигурируемо):* все деструктивные действия — GC веток, delayed-GC, scrubber-удаление — запрещены; разрешены только dry-run-сверки. Поступающие delete-операции каталога принимаются, но исполняются после карантина.
    - *Двусторонняя сверка перед любым удалением:* реконсиляция storage→catalog — timeline'ы, существующие в S3/placement-БД, но отсутствующие в каталоге, **воскрешаются** записями каталога (state `recovered`) вместо пометки сиротами; согласовано с апстрим-семантикой scrubber (dry-run default, удаление только явным флагом, §2). Outbox-воркеры идемпотентны — повторное исполнение недеструктивных операций после restore безопасно.
    - Учение restore-карантина — Прил. D.14; рекомендация по retention-окнам — Прил. G.

---

## 9. Оркестрация апгрейдов

Порядок: **storage controller → safekeepers (по одному, кворум сохраняется) → pageservers (shard-aware, через прогретые secondary) → прокси-флот (rolling, soft-drain соединений) → gate-флот (rolling с graceful drain шардов — без паузы wake, §4.3) → пулер-флот (per-shard rolling) → computes (лениво, при следующем wake/restart; рекомендован weekly restart для подхвата образов)**. Канарейка + health-gates на каждом шаге; правило «не пропускать минорные версии» оператора; откат по нарушению gate. Обновление апстрим-пина — по процедуре Приложения E (contract-drift CI до бампа). Схема control-plane-БД — версионируемые миграции в стиле expand/contract (обратная совместимость на один релиз). Storage version migration — только для инфра-CRD. Совместимость K8s: в пределах поддерживаемых веток (на июнь 2026 — 1.34–1.36), version skew узлов в допустимом окне.

---

## 10. Тестирование и поставка

**Поставка:** Helm как первичный канал (OLM опционально); SBOM и подписанные образы к GA — включая own-build образы компонентов Neon; образы Neon собираются собственным pipeline'ом из pinned-коммита апстрима и пиннятся по digest собственного registry (§2); обновление пина — через contract-drift CI (Приложение E). Установка: sync-wave PKI → вебхук(+PDB) → CRD; совместимо с ArgoCD/Flux.

**Пирамида тестов:** unit + envtest → kind-матрица (K8s 1.34/1.35/1.36 × pinned-версии Neon) → контракт-тесты внутренних интерфейсов против пина (Приложение E; запускаются и при каждом бампе пина) → e2e (lifecycle через каталог-API, scale-to-zero/wake, миграция шарда без разрывов, drain, GC/scrubber, PITR-restore-учения, conversion инфра-CRD + storage version migration, pooled-путь со SCRAM pass-through под ротацией пароля) → chaos (LitmusChaos/Chaos Mesh):
- отказ S3 с проверкой backpressure-отсечки (write-stop при ~80%, не crash; восстановление);
- отказ control-plane-БД (матрица деградации §8.3: активные живут, wake 429, suspend-пауза, gate-реплики слагают шарды);
- fenced stale shard-owner (зависший владелец не пишет после перехвата шарда);
- kill -9 реплики gate-флота под wake-нагрузкой (пауза только затронутых шардов, в бюджете §7) и partition реплики **только от control-plane-БД** (сложение владения по heartbeat);
- TOCTOU-инжект (попытка запроса между шагами suspend-конвейера — конвейер отменяется);
- wake-DoS (шторм неаутентифицированных подключений на прокси- и pooled-фронты — compute не просыпаются; per-source-IP пенальти работают; auth-бюджет endpoint'а-жертвы не выеден);
- restore-drill: восстановление control-plane-БД на T−1ч (детекция по seq, карантин держит GC/scrubber, сверка воскрешает каталог);
- noisy-neighbor на shared-пулере (отсечки per-tenant работают).

**Нагрузочный профиль:** ≥10⁴ endpoint'ов через каталог-API; SLO-отчёт по §7; пиковые wake-шторма; профиль нагрузки control-plane-БД по модели §4.4 (Прил. D.12).

**Миграция с MVP-оператора.** Инвентаризация: CRD `Cluster`/`Project`/`Branch`/`Pageserver`/`Safekeeper` группы `neon.oltp.molnett.org` (идентификаторы данных — `spec.tenantId` Project и `spec.timelineID` Branch). Инструмент миграции читает все пять типов MVP-CR и создаёт: инфраструктурные CRD нового оператора + записи каталога через API (идемпотентно, Idempotency-Key из UID исходных CR). **Данные не мигрируются** — те же `tenant_id`/`timeline_id` в том же S3. Порядок cutover: (1) заморозить мутации в MVP; (2) остановить MVP-оператор (компоненты Neon продолжают работать); (3) развернуть новый storage controller и принять существующие tenant'ы attach-with-generation (§2); критично: выдаваемые generation-номера обязаны строго превосходить уже записанные в S3 (суффиксы index_part) — новый контроллер либо переиспользует placement-БД старого контура, либо перед первой выдачей восстанавливает актуальный generation per-tenant из S3/старой placement-БД (выбор пути и параметры — Прил. D.16); монотонные generation-номера отсекают устаревшие attachments; (4) дождаться notify-attach/готовности маршрутов; (5) переключить DNS/SNI на новый прокси/пулер-фронт; (6) включить scale-to-zero per-project постепенно. Rollback до шага 5 тривиален: MVP-объекты не удаляются до подтверждения; после шага 5 откат — обратное переключение DNS (generation-механика допускает повторный attach старым контуром только с ручным вмешательством — документируется как осознанный шаг). Привязка к roadmap — M5.

---

## 11. Roadmap

- **M0 — Фундамент + измерительный стенд.** Инфра-CRD v1alpha1, level-triggered реконсилеры, SSA, leader election; схема control-plane-БД целиком (role_secrets + gate-шарды + outbox + ядро каталога + principals + партиционирование operations/audit, §4.4); внешние S3/PG; own-build pipeline образов из пина апстрима (§2) + контракт-тесты Приложения E; базовые NetworkPolicy/RBAC; задачи стенда (Прил. D). *Выход:* ресурсы создаются в любом порядке; образы всех компонентов Neon воспроизводимо собираются own-pipeline'ом из пина; inferred-контракты подтверждены; отчёт измерений с числами (включая профиль нагрузки CP-БД и replenish_time).
- **M1 — Каталог-API + day-2 + ядро cold-start.** REST/gRPC каталог (projects/branches/endpoints/operations, outbox); саги drain/GC; финализаторы + delayed-GC + `storage_scrubber` (ноль сирот в S3 после delete) + **restore-карантин с двусторонней сверкой** (§8.11); compute-config сервис (notify-attach); тёплые пулы + late-binding identity + prewarm + **авторазмер по формуле §3.7**. *Выход:* ветка через API за < 1 с; cold-start в SLO на стенде; миграция шарда в SLO; restore-drill зелёный.
- **M2 — Runtime plane целиком.** Прокси-флот + подсистема аутентификации (auth-до-wake, per-source-IP слой, storePasswords-синхронизация); **шардированный gate-флот с DB-native лидерством и fencing**; suspend/wake-конвейеры с барьером; tiered-пулеры + **pooled-путь со SCRAM pass-through и verifier-identity-инвариантом**; headroom-политика. *Выход:* chaos «падение оператора под живым трафиком незаметно»; kill реплики gate в бюджете §7; wake-DoS отбит на обоих фронтах; TOCTOU-тест зелёный; pass-through под ротацией зелёный.
- **M3 — Профиль `full` (NeonVM) + read-реплики.** QEMU/KVM, плавный memory-скейл, LFC-автоскейл, live-миграция; read-реплики (`mode: readReplica`, §3.4) — профиленезависимы (NeonVM не требуют), поставляются в этой вехе. *Выход:* паритет автоскейла и cold-start с облачным Neon; read-only endpoint'ы работают в обоих профилях.
- **M4 — Мультитенантность и безопасность.** Квоты + `QuotaSuspended`; rate-limit веток; per-tenant S3 STS (AWS и MinIO); mTLS+JWT между всеми компонентами; audit. *Выход:* chaos «шумный сосед» не деградирует соседей; STS-скоупинг работает в обоих окружениях.
- **M5 — Зрелость и поставка.** v1beta1→v1 инфра-CRD; оркестрация апгрейдов (§9); полный chaos-сьют; нагрузка ≥10⁴ endpoint'ов; Helm/SBOM/подписи; **инструмент и runbook миграции с MVP (attach-with-generation, §10)**. *Выход:* смена версии CRD без даунтайма; апгрейд флота без разрывов; SLO выдержаны на эталоне; takeover MVP-инсталляции на стенде без потери данных.
- **GA.** Выходные критерии: ≥2 инсталляции вне эталонного стенда прожили ≥30 дней в рамках SLO §7 без инцидентов P1; полный chaos-сьют §10 зелёный на двух последовательных релизах; takeover MVP-инсталляции проведён вне стенда минимум однажды; TCO-условия применимости (§3.7) опубликованы в документации. Перед объявлением — переоценка по триггерам: PgDog 1.0, возобновление PgCat, миграция апстрима NeonVM на иной гипервизор.
- **M6 (пост-GA).** Serverless-драйвер (SQL over HTTP/WebSocket); опциональный декларативный фасад каталога (CRD-клиенты API).

---

## 12. Рассмотренные и отклонённые альтернативы

- **Продуктовый каталог в CRD (модель MVP)** — envelope etcd (квота 2 GiB/реком. 8 GiB; ~3 MiB памяти API-сервера на CRD-тип; стоимость LIST/watch; MVCC-раздувание от статус-апдейтов на каждый wake/suspend), conversion-миграции 10⁴–10⁵ объектов через вебхук; прецедент деградации — Crossplane #2895. Отклонено.
- **Двухрежимность «CRD-каталог для малых инсталляций + API для больших»** — два источника истины для одних сущностей, миграционная сага между режимами, двойная матрица тестов и документации навсегда. Control-plane-БД обязательна в любой инсталляции (auth + gate), поэтому «лёгкого режима без БД» не существует и второй режим ничего не экономит. Отклонено.
- **Единственный глобальный gate owner (выборы на Kubernetes Lease)** — каждый failover и каждый деплой дают до ~15–20 с **cluster-wide** паузы wake (leaseDuration 15 с + retryPeriod 2 с, §2) против wake SLO p99 1,5 с; единственный не-HA компонент runtime plane; throughput-потолок одного процесса при штормах. Отклонено в пользу шардированного владения (§4.3).
- **Лидерство gate-шардов на Kubernetes Lease при состоянии в control-plane-БД** — два домена отказа: реплика, потерявшая только БД, держит Lease и молча стопорит свои шарды. Отклонено: лидерство DB-native (lease-строка + advisory-lock + heartbeat в той же БД).
- **LISTEN/NOTIFY как несущий канал инвалидации/событий** — коммит транзакции с NOTIFY сериализуется глобальной блокировкой очереди (§2), в одной БД с hot-path gate-записями это коллапсирует p99. Допущен только как редкий сигнал «проснись и опроси» с обязательным polling-fallback. Отклонено как несущий канал.
- **Statement-admission-барьер в живых прямых сессиях** — отсутствует в апстриме и ванильном Postgres; реализация требовала бы форка compute (не-цель §1.3). Семантика `directSessions` определена честно через terminate/закрытие сессий и PAUSE пулера (§3.9). Отклонено.
- **wake-до-auth** — ломает cold-start SLO для неудачных попыток и открывает DoS-амплификацию; противоречит модели апстрима (wake строго после успешной аутентификации). Отклонено.
- **`auth_query` как путь аутентификации** — требует живую БД, несовместим со спящими compute; допустим только внутри dedicated-пулеров alwaysOn-тенантов, не как default. Отклонено для auth-пути.
- **Passthrough SCRAM до compute на direct-пути** — несовместим с wake-on-connect и терминацией channel binding на прокси; остаётся `directRouting` escape hatch (подразумевает `alwaysOn`). Отклонено как default. (На pooled-пути SCRAM pass-through PgBouncer — иное: терминация у пулера + переиспользование client key, §5.)
- **Pooled-путь через прокси (client → proxy → pooler → compute)** — лишний hop латентности, двойная терминация SCRAM либо проброс ключей между компонентами, удвоение конфигурации маршрутов; не даёт ничего, чего нет у прямого pooled-фронта с теми же `role_secrets`/gate/лимитами. Отклонено.
- **Gate-состояние в placement-БД storage controller** — ставит БД миграционного компонента на путь каждого wake: её отказ блокировал бы главную фичу продукта, а не только миграции; нарушает инвариант плоскостей. Отклонено.
- **Пулер внутри compute (модель облака Neon)** — рвёт pooled-сессии при suspend; противоречит контракту сессий §3.9. Отклонено.
- **PgCat как default** — пулер фактически не развивается с конца 2024. **PgDog как default** — pre-1.0 шардинг, AGPL-3.0. **Supavisor как default** — +латентность, session-only prepared statements, чужой опер-профиль. **Собственный пулер** — NIH. Все — опции за `PoolerProvider`.
- **Pull как первичный механизм реконфигурации** — латентность и нагрузка поллинга; остаётся fallback'ом.
- **Порт NeonVM на cloud-hypervisor** — live-миграция CH не кросс-версионная; выигрыша нет; триггер пересмотра — миграция апстрима.
- **`full` как default** — bare-metal/KVM-барьер убивает adoption.
- **Замороженные публичные образы `neondatabase/*` как канал поставки** — отстают от активной разработки апстрима с сентября 2025 (без багфиксов и CVE-патчей), digest вне нашего контроля. **Сборка из соседнего клона на машине разработчика (модель MVP)** — невоспроизводимо, без supply-chain-гарантий. Оба варианта отклонены в пользу собственного build-pipeline из pinned-коммита апстрима (§2).
- **CNPG-зависимость** — обе PostgreSQL внешние по условию.
- **Хранение прогресса саг в `status`** — теряется при restore; противоречит level-triggered модели.

---

## Приложение A. Матрица обещаний профилей

Таблица §3.7 — публичная матрица «что обещаем / что явно не обещаем». Ключевые честные формулировки: «память вверх без рестарта — при наличии headroom; при его отсутствии возможен Deferred с ожиданием и fallback на RestartContainer/reschedule под PDB»; «уменьшение памяти — best-effort, OOM-проверка kubelet не гарантирует»; «compute-узлы lite — без static cpu/memory-manager policy»; «`directSessions: block` — это запрет новых подключений и ожидание добровольного закрытия прямых сессий, а не statement-барьер; при постоянных прямых подключениях эквивалентен alwaysOn»; «cold-start SLO действует при соблюдении формулы warm_target §3.7»; «full: точный memory-механизм NeonVM (memorySlots vs virtio-mem) фиксируется на M0».

## Приложение B. Scoring пулер-топологий (1–5, выше — лучше)

| Критерий | Один shared-флот | Per-tenant поды | **Tiered** |
|---|---|---|---|
| Изоляция noisy-neighbor | 1 | 5 | 4 |
| Blast radius рестарта | 1 | 5 | 4 |
| Стоимость реконфигурации (динамические endpoint'ы) | 1 | 4 | 5 (consistent hashing + per-shard RELOAD) |
| Ресурсоэффективность при 10⁴ мелких тенантов | 5 | 1 | 4 |
| Auth без живой БД | 3 | 3 | 5 (auth_file из верификаторов + SCRAM pass-through к compute) |
| **Итог** | **11** | **18** | **22** |

Все три топологии используют один pooled-фронт (§5): client → pooler → compute, терминация TLS/SCRAM на пулере, wake после аутентификации; различие — только в раскладке инстансов.

## Приложение C. Scoring размещения каталога (1–5 × вес)

| Критерий (вес) | Каталог в CRD | **Каталог в control-plane-БД** | Двухрежимный |
|---|---|---|---|
| Масштаб 10⁴–10⁵ объектов (30%) | 1 | 5 | 5 |
| Единственность источника истины / простота (25%) | 4 | 5 | 1 |
| GitOps-управление инфраструктурой (15%) | 5 | 5 | 5 |
| Стоимость версионирования/миграций (15%) | 2 | 5 | 2 |
| Синергия с обязательной auth/gate-БД (15%) | 1 | 5 | 4 |
| **Взвешенный итог** | **2,5** | **5,0** | **3,3** |

Каталог в CRD упирается в etcd; двухрежимность платит простотой навсегда (двойной lifecycle, миграционная сага) при нулевой экономии — control-plane-БД обязательна в любом случае. Выбран каталог в control-plane-БД; GitOps полностью сохранён там, где он уместен — на инфраструктуре.

## Приложение D. Задачи M0-стенда

1. Подтвердить по исходникам pinned-образа имена/формат полей access-control-ответа и точные HTTP-маршруты прокси↔control-plane (`proxy/src/control_plane/messages.rs`, `client/cplane_proxy_v1.rs`), TTL и механизм инвалидации project_info-кэша (`proxy/src/cache/project_info.rs`).
2. Подтвердить механизм публикации верификаторов из `pg_authid` и имя флага store-passwords (grep `compute_tools/`); закрыть inferred-пункты Приложения F.
3. Точный путь reconfigure compute_ctl (`/configure` vs `/v1/configure`) и reloadability GUC (`neon.file_cache_size_limit`, `neon.pageserver_connstring`) по `openapi_spec.yaml`.
4. Числа stall при миграции шарда / cutover storctl (best/typical/worst) → финализация SLO §7.
5. Поведение backpressure-GUC на pinned-версии (история #1242): подтвердить управляемый write-stop при заданных lag-порогах и пороге 80% диска.
6. PgBouncer под нагрузкой: инкрементальный RELOAD (с #1157), prepared statements в transaction mode, масштабирование `so_reuseport`, память.
7. Headroom: латентность вытеснения balloon-подов и resize-up на упакованном узле; доля Deferred/Infeasible.
8. Тёплый пул: фактический cold-start с `/lfc/prewarm` в целевой сети; влияние IP-аллокации.
9. Механизм memory-скейла NeonVM (memorySlots vs virtio-mem) в pinned-образе.
10. Контракты notify-attach и notify-safekeepers на стенде: 423/429, push+pull, идемпотентность; для notify-safekeepers — generation-семантика и обновление `safekeeper_connstrings` через reconfigure.
11. **SCRAM pass-through e2e:** клиент → PgBouncer (`auth_file` из `role_secrets`) → compute (`pg_authid` через `apply_spec_sql`): успех при verifier-identity; провал при расхождении секретов; ротация пароля через API и через SQL+`storePasswords`; запрет forced user (#1461); поведение channel binding на pooled-фронте.
12. **Профиль нагрузки control-plane-БД** по модели §4.4 на 10⁴ endpoint'ов: чтения cache-miss, gate-UPDATE'ы под wake-штормом, heartbeat-батчи, outbox/audit; партиции operations/audit и их detach/drop; p99 по классам запросов против бюджетов §7; connection-бюджет через PgBouncer перед БД (session-соединения gate — мимо).
13. **Replenish_time тёплого пула** по компонентам (scheduler / image pull с `prepull: daemonSet` / container start / готовность compute_ctl / регистрация); валидация формулы §3.7 и авторазмера по EWMA на синтетических wake-профилях.
14. **Restore-drill:** восстановление control-plane-БД на T−1ч на стенде; детекция по `heartbeat_seq`/outbox-id; карантин блокирует GC/scrubber; двусторонняя сверка воскрешает записи каталога для живых timeline'ов; ни одного ложного удаления.
15. **Gate-шарды:** тайминги failover (kill -9 реплики; partition реплики только от control-plane-БД); zombie-сессия и истечение lease 6 с с агрессивными `tcp_keepalives_*`; корректность fenced-записи через `FOR SHARE` lease-строки под конкурентным перехватом; поведение выделенных session-соединений (advisory locks недопустимы через transaction-пулер — подтвердить деградацию при ошибочной конфигурации).
16. **Takeover с MVP:** attach-with-generation существующего tenant'а (известные `tenant_id`/`timeline_id` в S3) новым storage controller'ом; источник стартового generation — сравнить два пути: переиспользование placement-БД старого контура vs восстановление актуального generation per-tenant из S3 (index_part); подтвердить отсечение attach со stale generation; notify-attach; переключение SNI; rollback до переключения трафика; точные параметры API attach зафиксировать.

## Приложение E. Контракты внутренних интерфейсов и процедура обновления апстрим-пина

Оператор использует апстрим Neon как pinned-зависимость (образы собственной сборки по digest, привязанные к конкретному коммиту апстрима, §2) и реализует control-plane-сторону четырёх внутренних интерфейсов. Контракты фиксируются здесь и покрываются исполняемыми контракт-тестами; их прогон — обязательная часть CI и условие бампа пина.

**E.1 Контракт proxy ↔ control-plane.** Маршруты (D.1): `get_endpoint_access_control` (поля IP-allowlist / block_public / block_vpc), `get_role_secret` (stored SCRAM-верификатор; `None` → отказ без wake), `wake_compute`; Bearer-JWT; параметры устойчивости прокси — §2 (retry wake 8×100 мс×1.6; `wake_compute_lock` permits=0; `connect_compute_lock` shards=64/permits=100/epoch=10m/timeout=10ms); кэш project_info TTL 60 с + инвалидация §4.1.

**E.2 Контракт notify-attach (storage controller → compute-config).** `PUT {control_plane_url}/notify-attach`, Bearer-JWT, `NotifyAttachRequest { tenant_id, preferred_az?, stripe_size?, shards[] }`; семантика ответов 2xx / 429 (slow-down ~5 с) / 423 Locked (gate; без ретрая в итерации, `applied:false`) / 5xx (ретрай) / 400-401-403 (фатально); бэкофф до 10 попыток (warn после 3), таймаут 10 с, параллелизм 32, идемпотентность по payload; pull-fallback 30 с с джиттером. Параллельный маршрут `PUT {control_plane_url}/notify-safekeepers` — тело `{ tenant_id, timeline_id, generation, safekeepers: [{id, hostname?}] }`; та же семантика ответов/ретраев; на стороне compute-config транслируется в обновление `safekeeper_connstrings` + `safekeepers_generation` спеки и reconfigure (сверка точной схемы — D.10).

**E.3 Контракт compute_ctl ↔ compute-config (спека compute).** При старте compute_ctl запрашивает `GET {control_plane_url}/compute/api/v2/computes/{compute_id}/spec` → `ComputeSpecResponse { spec, compute_ctl_config: { jwks }, status }`; реконфигурация — `POST /configure` на HTTP-API compute с Bearer-JWT (aud `compute`, роль `compute_ctl:admin`); ответ `refresh-configuration-pending` трактуется как успех; точные пути/схемы — по openapi пина (D.3).

**E.4 Контракт SCRAM pass-through (pooled-путь).** Verifier-identity-инвариант (§5): идентичный stored-верификатор в `role_secrets` ↔ `auth_file` ↔ `pg_authid`; условия pass-through: клиентская аутентификация строго SCRAM, отсутствие forced user (#1461), совпадение salt+iterations; поведение при ротации (regen `auth_file` + reconfigure compute; старые server-соединения доживают). Тест — D.11.

**E.5 Контракт gate-шардов.** Namespace advisory-lock (`GATE_CLASSID`), схема `gate_shard_lease`/`gate_state`/`gate_members`, heartbeat 2 с / lease 6 с, захват CAS'ом по `expires_at`, epoch-инкремент при захвате, fenced-запись через `FOR SHARE` lease-строки в одной транзакции, монотонный `heartbeat_seq` как детектор restore (§8.11). Тесты — D.15, D.14.

**E.6 Процедура обновления пина.** Бамп пина — отдельный PR со следующими обязательными шагами: (0) own-build pipeline собирает образы кандидатского коммита (немодифицированный апстрим, §2) и публикует кандидатские digest'ы; (1) **contract-drift CI** — прогон контракт-тестов E.1–E.5 против кандидатского пина на стенде; (2) дифф-обзор каталогов `proxy/`, `compute_tools/`, `storage_controller/` между текущим и кандидатским коммитами — выполняется мейнтейнерами и AI-агентами сопровождения, отслеживающими апстрим; (3) kind-матрица + e2e на кандидате; (4) бамп digest'ов и матрицы совместимости. Несовместимость любого контракта блокирует бамп до адаптации; релизы оператора всегда ссылаются на прошедший процедуру пин. Каденс — за апстримом (по мере выхода значимых изменений), вне зависимости от каденса релизов оператора.

## Приложение F. Caveats

- **Inferred, подтвердить на M0 (Прил. D.1–D.3, D.16):** имена полей access-control-ответа (`allowed_ips`/`block_public`/`block_vpc`), точные HTTP-маршруты proxy↔control-plane (`get_role_secret`/`wake_compute`), TTL и механизм инвалидации project_info-кэша, механизм публикации `pg_authid`-верификаторов и имя флага store-passwords, путь reconfigure (`/configure` vs `/v1/configure`), точные параметры attach-with-generation для onboarding существующих tenant'ов.
- **Подтверждено чтением исходников:** порядок auth-до-wake; отказ без wake при отсутствии верификатора; параметры `wake_compute_lock` (permits=0) и `connect_compute_lock` (shards=64, permits=100, epoch=10m, timeout=10ms); retry wake 8×100 мс×1.6; деривация `AuthKeys::ScramSha256`; семантика 423/429 notify-attach.
- **Условия SCRAM pass-through PgBouncer** (клиент по SCRAM; идентичный секрет; без forced user — #1461) подтверждены документацией/issues; поведение при ротации и с channel binding на pooled-фронте проверяется e2e (D.11).
- **Числа cold-start (0,6–0,75 с) и live-миграции (~100 мс)** — данные апстрима на его инфраструктуре; в self-hosted валидируются на M0; формула warm_target калибруется замером replenish_time (D.13).
- **Дефолты sizing** (выживание 1 ч, фактор 1.5, backpressure при 80%; gate: K=256, heartbeat 2 с, lease 6 с; карантин restore 24 ч) — ориентиры; калибруются на стенде.
- **Backpressure-GUC** исторически ненадёжны (#1242) — проверка на pinned-версии обязательна до включения в дефолты.
- **Поведение session-advisory-lock при «тихой» смерти клиента** зависит от `tcp_keepalives_*` на стороне БД; worst-case ограничен lease 6 с (D.15). Advisory locks через transaction-пулер не работают — выделенные соединения gate идут мимо пулера перед CP-БД.
- **Бенчмарк Tembo** — единичное измерение на конкретном железе; решения по пулерам опираются на зрелость и активность сопровождения, не на пиковый tps.
- **MutatingAdmissionPolicy** GA только ≥1.36; в дизайне мутации не требуются (CEL-валидация GA с 1.30).
- **Заморозка публичных образов Neon** зафиксирована на июнь 2026 (последние теги — сентябрь 2025); если апстрим возобновит публикацию, own-build pipeline сохраняется как канал поставки (digest-контроль, SBOM/подписи), снижается лишь его срочность.
- **`lovablelabs/neon-operator`** — на июнь 2026 по README остаётся уровнем dev/test; активность после перехода к Lovable отслеживать как сигнал конкурентного давления; путь takeover его инсталляций — §10.

## Приложение G. Recommendations

1. **M0 немедленно.** Зафиксировать пин апстрим-коммита, поднять own-build pipeline образов (§2) и стенд, закрыть inferred-пункты (D.1–D.3) **до** первой строчки кода auth-подсистемы — её контракт зависит от точных маршрутов прокси; контракт-тесты Приложения E писать одновременно с подтверждением.
2. **Схему control-plane-БД проектировать один раз и целиком** (role_secrets + gate-шарды + outbox + каталог + principals + партиции operations/audit) уже на M0: от неё зависят все вехи начиная с M1; outbox и version-колонки закладывать сразу.
3. **Sizing-формулу применить к каждому safekeeper-PVC при установке;** алерты time-to-full включить из коробки; backpressure-порог 80% — после подтверждения поведения GUC (D.5).
4. **Headroom 15% по умолчанию** на ComputePool; compute-узлы lite — без static cpu/memory policy; следить за долей Deferred (> 5% — увеличивать headroom).
5. **Порог dedicated-пулера** — по квоте проекта (например > 500 клиентских соединений или платный тир); PgDog включать только при доказанной нужде в многопоточности.
6. **Gate-дефолты:** K=256 шардов (immutable), реплик ≥3, heartbeat 2 с / lease 6 с; деплой gate-флота — только с graceful drain; алерт «шард без владельца дольше lease» — пейджинговый.
7. **Pooled-путь:** verifier-identity обеспечивать конструктивно — `auth_file` и спека compute генерируются из одного источника (`role_secrets`); запрет forced user в pooled-определениях — валидация на генераторе конфига; `prepull: daemonSet` и pooled-фронт включены по умолчанию.
8. **Перед control-plane-БД — PgBouncer** (transaction mode; session-соединения gate-реплик — мимо); месячные партиции operations/audit с retention 90/365 дней из коробки; мониторинг p99 по классам запросов §4.4 — с M0.
9. **Restore-карантин 24 ч по умолчанию;** деструктивный GC/scrubber — только вне карантина и только после двусторонней сверки; restore-drill (D.14) — в регулярные учения вместе с PITR.
10. **Тёплый пул:** `warmTarget.mode: auto` по умолчанию; static-значения трактовать как пол; алерты прогноза исчерпания — из коробки; wake p99 > 1,5 с — триггер пересмотра sizing'а пула (replenish_p99, max-границы).
11. **TCO-честность в документации:** публиковать пол стоимости §3.7 и условие применимости (десятки тенантов с idle-профилем); для инсталляций с единицами постоянно активных БД рекомендовать `alwaysOn`-профиль или обычный PostgreSQL.
12. **Триггеры пересмотра решений:** PgDog 1.0 (кандидат в default для high-throughput); возобновление PgCat; миграция апстрима NeonVM с QEMU; wake p99 > 1,5 с (warm-pool sizing); рост LIST-латентности каталога (индексы/партиционирование control-plane-БД, не возврат в CRD); доля zombie-перехватов gate-шардов > 1% failover'ов (пересмотр lease/keepalive).
