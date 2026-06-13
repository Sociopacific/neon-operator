# Роадмап разработки

Рабочий план реализации [RFC v1.18](rfc-architecture-v1.18.md). Вехи и выходные критерии — §11 RFC; здесь — их разбивка на фазы и задачи **строго в порядке разработки** (каждая задача опирается только на предыдущие). Ссылки вида §x / D.x / E.x — на разделы, стендовые задачи и контракты RFC.

Статусы: `[ ]` не начата · `[~]` в работе · `[x]` готова.

**Грубые длительности** (соло-разработка + AI-агенты; ориентиры для реалистичности decision point'ов, не обещания): Ф0 ≈ 2–3 нед · Ф1 ≈ 2–4 нед (соуки параллелятся с Ф2) · Ф2 ≈ 4–6 нед · Ф3 ≈ 6–8 нед · Ф4 ≈ 8–10 нед · Ф5 ≈ 4–6 нед · Ф6 ≈ 4–6 нед · Ф7 ≈ 2–3 нед · Ф8 ≈ 4–6 нед. Итого до M5 ≈ 9–12 месяцев. **Стратегия апстрима (реш. 2026-06-13, RFC v1.17/G.13): апстрим подтверждённо мёртв ⇒ форкаем и лениво развиваем; upstream-PR не подаём (поданные закрыты); own-front — develop-as-needed; decision point растворён.** Детали — RFC §12/G.13, формализовано задачей P1.10.

---

## Фаза 0 — Пин, образы, стенд, стаб-cplane

Ничего нельзя ни строить, ни мерить, пока нет воспроизводимых образов, работающего вручную стенда и нашей стороны контрактов. (RFC: M0, §2, G.1)

- [x] P0.1 Выбрать и зафиксировать пин апстрима → `docs/upstream-pin.md`: пин = main HEAD `8f60b04d` (2026-05-25), pin-worktree `/home/sociopacific/neon-pin`. **Установленный факт:** публичная разработка Neon остановилась 31.07.2025 (11 коммитов за 10 месяцев после, релизные теги заморожены июлем) — предпосылка «год чужих фиксов» не существовала; июльский клон = граница активной эры, дельта до HEAD тривиальна
- [x] P0.2 **RFC v1.15 — пересмотр upstream-стратегии по фактам заморозки** (решение пользователя 2026-06-10): contract-drift риск ≈ 0 для монорепо, но **PG-субмодули живы и получают security-миноры** (пин: 17.5, форк: ≈17.8 — см. upstream-pin.md) — спроектировать процедуру бампа субмодулей независимо от монорепо-пина (расширение E.7); upstream-PR (G.13) подаются «без ожиданий»; механизмы, ждавшие апстрим (self-fencing, `/terminate(if_idle)`, `/status`-поля), проектируются с компенсациями как **основным** путём; decision point own-front переносится с P5.7 на конец Фазы 2; легализация минимального build-патча (h3-pg rot) как исключения из «без модификаций»; каскад в роадмап. Ревью-цикл по протоколу. *(Стратегия впоследствии пересмотрена 2026-06-13 — RFC v1.17/G.13: апстрим подтверждённо мёртв ⇒ форк-и-лениво, upstream-PR сняты, carry-patch легализован; см. шапку и задачу P1.10.)*
- [x] P0.3a Own-build вертикальный срез: `hack/neon-build/build.sh` собрал из пина 8f60b04 `neon-storage` + `neon-compute-node-v17` → `localhost:5000`, digest'ы в upstream-pin.md; build-патч h3-pg применён; бинари запускаются, endpoint_storage и pgvector подтверждены. Старый пин сохранён под тегом `d96cea191`
- [x] P0.3b Полнота PG-мажоров + герметичность: compute v14–v17 собраны и в registry (6 образов с тегом пина, digest'ы в upstream-pin.md); build-tools self-built из in-repo Dockerfile (ghcr-зависимость снята); провенанс — РАНТАЙМОМ до push (`git-env:<пин>` у storage, `build_tag` у compute_ctl, мажор PG per-образ; grep бинаря запрещён — LLVM фрагментирует короткие литералы, стоило двух лишних раундов); repush-guard (fail-closed) + ассерт чистоты pin-worktree + digest-карта по мажорам в e2e; bundle монорепо+субмодулей (gitlink из ls-tree) + MANIFEST; 404-корень h3-pg в extension-tests нейтрализован патчем 0003. Оффлайн-инвариант E.7 сужен честно: git-слой покрыт, зеркало тарболов → вход P0.3c
- [x] P0.3c CI этапа 1 (systemd-таймеры + CI-агностичные `hack/ci/`; Forgejo — пересмотр на P0.7): nightly pin-sync (3-сторонний digest-drift + gitlink'и по-строчно, якорь — сам док, fail-closed, мета-надзор свежести гейта), nightly гейт (health-précheck стенда/`stand-down`, WIP-gofmt guard, new-dirt ассерт с атрибуцией коммита), weekly GC кэша к бюджету 400 GB (`--reserved-space`), on-demand build-юнит с noop-путём; замки в инструментах (L2 в build/bundle, L1 в make/up/down, динамические FD), RuntimeMaxSec на юнитах, алертинг fail-closed (trap + skip-файл отдельно); registry: 127.0.0.1 + kind-only сеть (co-tenant'ы с bridge отрезаны). Зеркало тарболов → P0.3d (сплит)
- [ ] P0.3d *(не гейтит выходы Ф0/Ф1 — никакая задача на неё не опирается; исполнить при первом окне или к первому бампу E.7)* Зеркало ext-тарболов сборки compute (закрытие оффлайн-инварианта E.7 для пересборки; выделено сплитом из P0.3c): mirror-хост + URL-rewrite класса build-патча + наполнение ~59 артефактов с ревизией контрольных сумм; off-host копия бандлов/registry-тома — сюда же при появлении второй машины; + GC registry-тома (registry:2 не убирает осиротевшие блобы сам) и ротация ~/neon-bundles (входы ревью P0.3c)
- [x] P0.4a Эталонный стенд (инфра): `hack/stand/{up.sh,down.sh,*.yaml}` — kind `neon-stand` пересоздан чисто с registry-mirror (containerd `hosts.toml`, идемпотентно) + `neon-registry` в сети kind на именованном томе; Garage (S3) + Postgres(storcon) + секреты; ассерты: bucket, SELECT 1, **узел тянет `localhost:5000/neon-storage:8f60b04` через зеркало** (находка P0.3a-F2 закрыта доказательно). CP-БД — к P0.6. Решение пользователя: валидация own-build — **через MVP-оператор** (изменение исходной формулировки «скриптами без оператора»)
- [x] P0.4b-i Configurable compute-ref (вход F3 ревью P0.4a): поле `ComputeImage` на Cluster CR — шаблон с одним `%d` (мажор PG), CRD default `neondatabase/compute-node-v%d` + Pattern; `resolveComputeImage` в Branch-контроллере; попутно активированы инертные Enum/default-маркеры PGVersion (находка ревью). Известное ограничение: смена поля не катит существующие Deployment'ы (нет Watches на Cluster) — пропагация уйдёт в image-rollout Ф2
- [x] P0.4b-ii e2e-харнесс под стенд (входы F1/F2 ревью P0.4a): BYO-cluster режим Makefile-харнесса (`E2E_BYO_CLUSTER`, цель `test-e2e-stand`, двойной guard от сноса стенда); фикстуры `createInfra` = стендовые манифесты через `hack/stand/kustomization.yaml` (apply -k, generation-aware rollout status) — MinIO-дубликат удалён; teardown владеет только своим (CR bottom-up + GC-wait, ns/оператор/инфра остаются в BYO); защита от stale-image/незанятого lease/жёстких абортов. Прогоны: стенд 3/3 + re-run на грязном 3/3 + ephemeral 3/3
- [x] P0.4b-iii Lifecycle-гейт на own-build ЗАКРЫТ: полный цикл (cluster→PS/SK→project→branch→compute→SELECT 1) зелёный на `localhost:5000/*:8f60b04` в обоих режимах харнесса; e2e пиннит образы через `E2E_NEON_IMAGE`/`E2E_COMPUTE_IMAGE` и ассертит ref + imageID-digest (провенанс = upstream-pin.md, ловит same-tag-перепуш при IfNotPresent-кэшах); вход F1 закрыт sideload'ом (`docker pull`+`kind load` для localhost-refs, ручка `E2E_SIDELOAD`); era-маркер remote-состояния стенда (быстрый fail вместо смешения эр); PVC-герметичность прогонов; попутно вычищены PullAlways у pageserver и busybox:latest (старты подов не зависят от живых реестров). Входы P0.3b: build.sh — отказ от same-tag-перепуша; синхронное обновление digest-дефолтов suite + upstream-pin.md после ребилдов
- [x] P0.5 Сверка inferred-фактов **на пине** (`/home/sociopacific/neon-pin`) + дифф против июльской базы (`/home/sociopacific/neon`, 11 коммитов — особо #12899 в auth-пути прокси и #12873 в safekeeper): маршруты и поля proxy↔CP (D.1), публикация верификаторов / store-passwords (D.2), путь reconfigure и reloadability GUC (D.3), Redis-каналы и ClientKey-кодпас (D.19), параметры attach-with-generation (D.16); слом допущений RFC — правка RFC до кода
- [x] P0.6 **Стаб-cplane**: минимальный HTTP-сервис нашей стороны контрактов — `get_endpoint_access_control` (роль-секрет — поле ответа; отдельного `get_role_secret` на пине нет — P0.5) / `wake_compute` (статические ответы с `server_name`), приёмник `notify-attach`/`notify-safekeepers`, `GET .../spec`. Это (а) fixture исполняемых контракт-тестов E.1–E.3, (б) делает P0.5 и 1.x выполнимыми против живого прокси, (в) фронт-лоадит самый рискованный интеграционный узел (поведение немодифицированного прокси); эволюционирует в 3.3/4.2
- [x] P0.7a Контракт-тесты E.1 в CI: `test/contract` (build-тег, скрыт от make test) гоняет НЕМОДИФИЦИРОВАННЫЙ own-build прокси против in-process стаба (`NewStubServer`) — E.1 happy SCRAM→wake→SELECT 1, auth-до-wake на холодном кэше, кэш-хит, E.6-негатив (server_name⇒TLS, дискриминирующий оракул по proxy-логу); `make test-contract` + systemd `neon-contract` (nightly, fail-closed). E.2/E.3 — end-to-end на стенд-гейте (контракт-ассерт форм → P3.3)
- [x] P0.7b Процедура бампа пина E.7 как CI-job: оркестрация build.sh→contract→gate на кандидат-образах + digest-resync + gitlink-сверка; кандидат-режим патч-чека; shared-flock contract-джоба на pin-lock (вход P0.7a-F3). **Полный end-to-end прогон — при первом реальном бампе** (апстрим заморожен; authored+dry-run сейчас)
- [x] P0.8 Подать upstream-PR №1 (G.13, в режиме «без ожиданий» — см. P0.2): peer-IP + auth-outcome в контракте proxy↔CP *(исторически: PR #12911 подан; **закрыт 2026-06-13** при развороте на форк-стратегию — RFC v1.17/G.13; код сохранён как наш carry-patch по необходимости)*

**Выход фазы:** образы воспроизводимо собираются; Neon работает на стенде вручную; прокси аутентифицирует и маршрутизирует через наш стаб; inferred-пункты Прил. F закрыты на свежем пине; скорость дрейфа контрактов измерена.

## Фаза 1 — Измерения, гейтящие дизайн

Числа, от которых зависят решения §5/§3.6/§4.5; провал гейта — пересмотр соответствующего раздела ДО кода. **У каждого гейта указано, что он блокирует — провал одного не останавливает другие ветки**; пассивные соуки идут в фоне параллельно коду Ф2 (см. сквозные правила). (RFC: M0, Прил. D)

- [x] P1.1 D.12 — профиль нагрузки CP-БД по модели §4.4, синтетика *(гейтит: Ф2 целиком)*
- [x] P1.2 D.5 — поведение backpressure-GUC на пине, write-stop при ~80% диска SK *(гейтит: дефолты SK в P2.4)*
- [x] P1.3 D.4 — числа stall при миграции шарда / cutover storcon *(гейтит: финализацию SLO «реконфигурация шарда» §7)*
- [x] P1.4 D.6 — микро-инстансы PgBouncer: RSS, spawn→ready, плотность 10³/узел, SHOW POOLS-поллинг *(гейтит: Ф5, топология §5)*
- [x] P1.5 D.11 — SCRAM pass-through цепочка с восстановленным ClientKey, через стаб P0.6 *(гейтит: Ф5, pooled-путь)*
- [x] P1.6 D.17 — per-timeline стоимость; archive/unarchive и глубина цепочки; tenant detach/re-attach; **soak на 10⁴ timeline'ов — пассивный, в фоне** *(гейтит: P3.7 и ёмкостную модель §3.6)*
- [x] P1.7 D.18 — churn-envelope, латентность CNI, бюджеты API-вызовов — **на managed K8s** («облачная неделя»: временный GKE на споте; homelab-числа сюда непереносимы, а §4.5 публикует их как условие применимости managed) *(гейтит: Ф4, §4.5)* **[возвращена в Ф1 решением пользователя 2026-06-12 — бюджет закрыт $300 GCP free trial; включает облачные контрольные точки D.13 (P1.8): per-AZ пулы, кросс-AZ claim-цена, доля fallback-claim'ов, replenish на реальных нодах/prepull; смета: docs/plans/1.7.md]**
- [x] P1.8 D.13 — replenish_time тёплого пула по компонентам (homelab + контрольные точки в облачную неделю) *(гейтит: формулу §3.7)* **[homelab-часть выполнена, облачные точки → P1.7; результаты: docs/results/1.8.md]**
- [x] P1.9 Raw-дизайн семантики D.22 (поля `/status`: num_client_sessions/walsenders/autovacuum; `/terminate(if_idle)`) — семантика от нашего кода не зависит; дизайн+код готовы *(исторически: PR #12912/#12913 поданы и **закрыты 2026-06-13** при развороте на форк — RFC v1.17/G.13; код = наши carry-patch по необходимости; компенсации §3.9 — основной путь)*
- [x] P1.10 Отчёт измерений: вписать числа в SLO §7 / условия применимости **с указанием окружения рядом с каждым числом**; зафиксировать пересмотры, если гейты провалены **[выполнено: RFC v1.18 — §7-таблица +колонка «Замерено (окружение)», блок условий применимости (bare-metal-first), пересмотры §3.6/§3.7/§4.4/§4.5/§8.16; форк-страт-половина была в v1.17]**

**Выход фазы:** все «фиксируется после D.x», достижимые без собственных компонентов, заменены числами; дизайн-гейты пройдены или эскалированы.

## Фаза 2 — Оператор и storage plane

Декларативная инфраструктура: из CRD поднимается всё, что в фазе 0 поднималось скриптами. (RFC: M0, §3.3, §3.5, §3.6, G.2, G.8)

- [x] P2.1 Схема CP-БД **целиком** (G.2): `role_secrets` (branch-scoped), `gate_shard_lease/fence/state/members`, fenced job-очередь, outbox/operations (партиции), ядро каталога, principals, version-колонки; миграции expand/contract
- [x] P2.2 PgBouncer перед CP-БД (G.8, нормативное): transaction mode, session-обход для будущих gate-коннектов (декларативно: spec-генератор + wiring + golden; conformance-probe и колокация-warning вынесены в P2.2b)
- [x] P2.2b Валидация CP-БД-контура: непрерывный conformance-probe (§4.4 — синхр.реплика/p99-латентности по классам/готовность failover, condition+алерт) + колокация-warning (§3.1 — host:port CP-БД vs placement-БД); авто-rollout pooler при ротации CP-БД-секрета
- [x] P2.3 Инфра-CRD v1alpha1 — **NeonCluster** (корневой CRD + статический CEL: profile-enum, shards-immutable, replicas≥3, lease>heartbeat, non-empty BYO-refs); остальные 6 типов → P2.3b/c/d. Реконсилеры — P2.5
- [x] P2.3b Инфра-CRD: PageserverSet + SafekeeperSet (storage-пулы; SafekeeperSet — sizing-поля WAL-retention §3.6: s3OutageSurvivalSeconds/safetyFactorPercent/peakWriteRate) + CEL
- [x] P2.3c Инфра-CRD: RouterFleet + PoolerFleet (rate-limiter/lock-параметры, размеры/TTL кэшей, cplane request-timeout T; tier shared|dedicated, provider PgBouncer|PgDog|Supavisor, три §5 per-tenant отсечки) + CEL
- [x] P2.3d Инфра-CRD: ComputePool (тёплый пул, warmTarget auto|static, safetyCoefficient §3.7-аддитивный, headroom) + BackupPolicy (scrubber + retention + restore-карантин §8.11) + CEL
- [x] P2.4 PKI sync-wave — **внутренняя CA** (идентичность compute §6/§3.7): операторо-генерируемый self-signed ECDSA-корень в immutable TLS-секрете, pathLen=0, sync-wave до компонентов §10. Wildcard-фронт → P2.4b
- [x] P2.4b Wildcard-cert/DNS фронта (§3.8): `RouterFleet.tls` domain+issuerRef (cert-manager) ИЛИ BYO certSecretRef, all-or-nothing CEL; spec-генератор cert-manager Certificate `*.<domain>` (покрывает `-pooler`); эмиссия/hot-reload — P4.1 (домен на RouterFleet, не NeonCluster — когезия с прокси-флотом; NeonCluster-global — пост-GA мульти-флот)
- [x] P2.5 Реконсилеры storage plane — разбит на 4 подзадачи (разные подсистемы / blast radius; см. `docs/plans/2.5.md`); все a/b/c/d закрыты:
  - [x] P2.5a SafekeeperSet-реконсилер + §3.6 sizing-формула SK-диска (`disk ≥ peak_write_rate × s3OutageSurvivalSeconds × safety_factor`, дефолты P1.2): SafekeeperSet→N member-STS с per-member ID, вычисленным PVC, resize-skip (immutable VCT → ResizeNotApplied, не hot-loop), prune orphan на scale-down
  - [x] P2.5b PageserverSet-реконсилер (→N member-STS + ConfigMap/Service на члена; зеркало P2.5a без §3.6-формулы; member-ID fnv32a для DNS-лимита; resize-skip по размеру И StorageClass через общий хелпер; prune orphan STS/ConfigMap/Service/PVC)
  - [x] P2.5c Генерация NetworkPolicy (§3.1/§6-allowlist storage plane): ingress-only политики broker/pageserver/safekeeper (владелец Cluster), peer'ы/порты по выверенной по пину матрице; opt-out `spec.networkPolicy.disabled` + non-gating warning-condition + teardown; storcon-ingress/egress/compute-tenant(P3.5) отложены
  - [x] P2.5d storage-controller requirements-валидация: непрерывный conformance-probe placement-БД (durable + sync-replica-at-HA, §8.2/mode-13, переиспользует движок §4.4) + non-gating condition `StorageControllerDBConformant` + метрики `neon_scdb_*`; fail-closed TLS на BYO-URI; rollback-детекция/PITR/quarantine (D.16) отложены
- [~] P2.6 kind-матрица CI: поддерживаемые версии K8s × пин (§10) — с этой фазы и навсегда. Сделано: `test-matrix.yml` (unit+envtest на K8s 1.34/1.35/1.36, минует сломанный make), self-hosted runner на сервере (без hosted-минут), lint→self-hosted, e2e version-ось (каркас→P2.7), безопасность (push/dispatch-only, dedicated-user), `docs/ci-self-hosted.md`; локально матрица зелёная ×3. **Осталось (нужен токен пользователя):** регистрация раннера + прогон матрицы на нём; полный e2e — P2.7
- [ ] P2.7 e2e: ресурсы создаются в любом порядке (level-triggered, Waiting-conditions); ручной tenant/timeline через storcon; psql SELECT 1
- [ ] P2.8 Persisted watermark в S3 (детектор restore, §4.3) — пишется уже отсюда, читателей пока нет
- [ ] P2.9 **Форк-постура + own-front-as-needed (G.13, выход M0):** decision point own-front **растворён** решением 2026-06-13 (апстрим мёртв → форкаем; RFC v1.17/G.13) — выбор «идти ли независимо» сделан. Здесь: (а) завести репозиторий форка с дисциплиной «документированный пин + обоснованные патчи» (провенанс P0.3b); (б) настроить **upstream-watch** (периодический скан мёртвого-но-открытого апстрима на полезные PR/issue → в форк); (в) own-front проектируем по потребности (§12), не по гейту. Исполнительный слот own-front при необходимости — окно Ф3–Ф5

**Выход фазы = выход M0** (§11): кластер из CRD в любом порядке; образы из пина; контракт-тесты зелёные; отчёт измерений.

## Фаза 3 — Каталог и базовый lifecycle

Продуктовые сущности и «ветка за секунду» — пока без прокси: computes always-on, доступ прямым psql. (RFC: M1, §3.4, §3.6, §3.7)

- [ ] P3.1 Каталог-API: projects/branches/endpoints CRUD, outbox + идемпотентные воркеры, operations, Idempotency-Key, rate-limit, principals/ACL (JWT-выдача/валидация — зародыш сервис-auth, см. P4.1)
- [ ] P3.2 Роли и верификаторы: `role_secrets` branch-scoped, копирование при ветвлении, инжект в спеку compute (`apply_spec_sql`); floor-валидация `afterSeconds` (§3.3)
- [ ] P3.3 Compute-config (эволюция стаба P0.6): `GET /compute/.../spec`, `/notify-attach`, `/notify-safekeepers`, reconfigure; контракт-тесты E.2/E.3 в drift-CI
- [ ] P3.4 Endpoint-storage: LFC offload→S3→prewarm (§3.8)
- [ ] P3.5 Pool-manager: тёплые пулы per (CU×PG×AZ), prepull-DaemonSet, авторазмер EWMA; claim + late-binding identity (тенантный JWT + scoped-серт (tenant,timeline,endpoint,component) + NetworkPolicy)
- [ ] P3.6 Саги drain/GC: финализаторы, delayed-GC, scrubber-интеграция, restore-карантин + двусторонняя сверка (§8.11), читатели watermark
- [ ] P3.7 Timeline archival: leaves-first оркестрация, политика Secondary→Detached, deep-cold-путь с проактивным unarchive (§3.6) — по числам из P1.6
- [ ] P3.8 D.14 — restore-drill (T−1ч, карантин, воскрешение каталога)

**Выход фазы = выход M1** (§11): ветка через API < 1 с; cold-start (claim из пула, прямой psql) в SLO; archive/unarchive работает; restore-drill зелёный.

## Фаза 4 — Runtime plane: auth, gate, suspend/wake

Сердце serverless-пути. Порядок внутри фазы жёсткий: auth работает до gate (против always-on compute), gate — до wake-конвейера. (RFC: M2 первая половина, §4, §3.9)

- [ ] P4.1 Redis-шина (`proxyBus`) + деплой прокси-флота (RouterFleet: кэш-флаги, request-timeout T) + L4-фронт с nftables/eBPF per-IP слоем (§3.8, везде — не только bare-metal) + **сервис-auth каркас**: выдача/валидация JWT для всех внутренних RPC, mTLS-скелет между компонентами (E.1/E.2 требуют Bearer уже здесь; фаза 7 потом только доводит покрытие — иначе ретрофит всех RPC)
- [ ] P4.2 CP-API маршруты прокси (E.1, эволюция стаба P0.6): `get_endpoint_access_control` (incl. `role_secret`; +(endpoint,role)-лимиты cache-miss), `wake_compute` с `server_name`; auth-до-wake против always-on compute; Redis-инвалидация при ротации
- [ ] P4.3 storePasswords reverse-sync: ingestion-путь compute → CP-API (механизм из D.2/0.5), публикация верификаторов из `pg_authid` (§4.1)
- [ ] P4.4 Gate-флот: lease/fence-строки, двухпутевой захват (crash/zombie + добор lock'а), heartbeat SKIP LOCKED, кооперативный ребаланс, fenced job-очередь; chaos D.15
- [ ] P4.5 Wake-конвейер: транспорт §4.3в (RPC к владельцу, short-poll джоб), admission-лимит с приоритетными классами, anti-flap, дедлайн W; D.21
- [ ] P4.6 Suspend-конвейер: idle-опрос gate-владельцем (allowlist-порт compute_ctl), SQL-зонд финальной проверки, PAUSE-барьер, `/lfc/offload`+`/terminate` fenced-заданием; D.22
- [ ] P4.7 Смерть compute / superseded-изоляция: debounce-детектор, терминация прежней generation, egress-отсечение на фронтах, reconcile «≤1 claimed-под»; D.24. Глубинная защита — self-fencing lease как **наш форк-патч (carry-patch по необходимости)**, семантика финализируется здесь; основной путь — egress-отсечение (upstream-PR не подаём, RFC v1.17/G.13)
- [ ] P4.8 Крипто-идентичность e2e: негативные тесты sibling-ветка и primary↔реплика↔пулер по stale-IP; D.23; контракт-тесты E.5/E.6 в drift-CI
- [ ] P4.9 **Наблюдаемость serverless-пути**: метрики и алерт-сет §7 для построенного (прогноз пула, остаточное окно suspend, шарды без владельца, restore-карантин, time-to-full SK, незапланированные wake) + дашборд — половина safety-аргументов RFC живёт в этих метриках

**Выход фазы:** scale-to-zero и wake-on-connect работают на direct-пути в SLO §7; chaos-подмножество зелёное; алерты §7 для direct-пути стоят.

## Фаза 5 — Pooled-путь

(RFC: M2 вторая половина, §5)

- [ ] P5.1 Pooler-host-агент: спавн/сборка микро-инстансов (сборка только при нуле клиентов), генерация auth_file из CP-БД, локальный резолвинг endpoint-dns→pod-IP + verify-full (D.25), client_idle_timeout default
- [ ] P5.2 Маршрутизация pooled через `wake_compute` (`-pooler` в endpointish), привязки endpoint→хост в CP-БД, спавн в бюджете wake
- [ ] P5.3 Wake-on-statement: адаптивный SHOW POOLS-поллинг, RECONNECT+RESUME; SLO p99 < 2,5 с
- [ ] P5.4 Pass-through e2e под ротацией пароля (через API и через SQL+storePasswords) и ветвлением (контракт-тест E.4 в drift-CI)
- [ ] P5.5 Dedicated-ярус (PoolerFleet tier=dedicated)
- [ ] P5.6 Метрики/алерты pooled-пути (доля fallback-claim'ов, осцилляции, ёмкость флота) + chaos M2 полностью: оператор-kill под трафиком, wake-DoS на оба фронта, noisy-neighbor
- [ ] P5.7 Контрольная сверка upstream-статуса перед выходом M2 (RFC v1.17/G.13): живёт ли ещё форк PG (security-миноры — путь E.7), не сменилась ли лицензия монорепо, что полезного появилось в апстрим-watch для переноса в форк; форк-постура (P2.9) подтверждается или (при смене лицензии и т.п.) пересматривается

**Выход фазы = выход M2** (§11).

## Фаза 6 — Автоскейл, реплики, full-профиль

(RFC: M3, §3.7)

- [ ] P6.1 Compute-autoscaler (метрики → решения resize) + headroom-контроллер (Deferred→taint→balloon→resize, гонка с replenish); D.7 chaos
- [ ] P6.2 Read-реплики (`mode: readReplica`, оба профиля)
- [ ] P6.3 Профиль full: NeonVM, memory-скейл (D.9), live-миграция, LFC-автоскейл
- [ ] P6.4 (условно — только если own-front реально понадобился и не уместился в окно Ф3–Ф5) own-front: остаток проектирования/прототипа. own-front — develop-as-needed (RFC v1.17/§12); основной слот при потребности — Ф3–Ф5; сюда попадает лишь хвост

**Выход фазы = выход M3** (§11).

## Фаза 7 — Мультитенантность и безопасность: полнота покрытия

Каркас сервис-auth построен в P4.1 — здесь доводится покрытие и аудит, не ретрофит. (RFC: M4, §6)

- [ ] P7.1 Квоты + QuotaSuspended + token-bucket веток
- [ ] P7.2 Компонентные S3-креды (STS/IRSA/MinIO)
- [ ] P7.3 Полнота mTLS+JWT-покрытия всех внутренних RPC (ревизия против §6) + audit-полнота
- [ ] P7.4 Chaos: noisy-neighbor не деградирует соседей; STS-скоупинг в обоих окружениях

**Выход фазы = выход M4** (§11).

## Фаза 8 — Зрелость и поставка

(RFC: M5, §9, §10)

- [ ] P8.1 v1beta1 CRD + conversion-вебхук (HA) + storage version migration
- [ ] P8.2 Оркестрация апгрейдов (§9: порядок, канарейки, health-gates)
- [ ] P8.3 Полный chaos-сьют §10 + AZ-drill (D.26) — **облачная неделя №2** (зоны на homelab отсутствуют)
- [ ] P8.4 Нагрузка ≥10⁴ endpoint'ов — managed K8s, окружение публикуется с числами; SLO-отчёт §7
- [ ] P8.5 Helm-чарт, SBOM, подписи (включая own-build образы)
- [ ] P8.6 Публичная документация: TCO-пол и условия применимости (G.11), envelope §4.5, клиентские контракты (deep-cold «warming up», direct-suspend 57P01, client_idle_timeout) — GA-критерий §11
- [ ] P8.7 Инструмент и runbook миграции с MVP (5 CRD, generation-протокол D.16); takeover на стенде

**Выход фазы = выход M5** (§11) → далее GA-критерии §11.

---

## Сквозные правила

- Каждая задача проходит строгий цикл `/execute-task`: код+доки → онлайн-проверка → план-файл → реализация → тесты → адверсариальное ревью (1 субагент + самоверификация) → коммит → результат-файл; одна задача за раз.
- **Исключение для пассивных прогонов:** многодневные соуки/измерения (P1.6 и подобные) запускаются и идут в фоне — активная задача следующей фазы в это время выполняется штатно; результаты соука обрабатываются как отдельная задача по готовности.
- **Задача не закрыта без своих метрик:** если построенный механизм фигурирует в алерт-сете §7 или его safety-аргумент звучит как «наблюдается метрикой» — метрика и алерт входят в критерии успеха задачи, не в «потом».
- **Окружение — часть результата измерения:** каждое число в SLO/условиях применимости публикуется с указанием, где оно снято (homelab / managed K8s / облачная неделя); непереносимые числа не выдаются за переносимые.
- Любое новое «компонент X делает Y» про апстрим — только со ссылкой на кодпас пина (урок ревью v1.6–v1.13).
- Contract-drift CI (E.1–E.6) обязателен с фазы 0 и пополняется в каждой фазе; kind-матрица — с фазы 2.
- Изменение RFC после заморозки — только через новую версию с ревью-циклом.
