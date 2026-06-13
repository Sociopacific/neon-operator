# 1.7/D.18 — облачная неделя (GKE). План: docs/plans/1.7.md

- `env.sh` — параметры (проект/регион/цены/образы); `up.sh N [dpv2|calico]` / `down.sh [--all]` —
  сессионный кластер (Spot, приватные ноды + `--enable-dns-access` для связи с CP, NAT), леджер
  node-hours в out/ledger.csv. **Жёсткий лимит жизни**: `up.sh` пишет `out/<cluster>.deadline`
  (по умолч. +2ч, override `LIFETIME=`), запускает detached force-delete и логирует время сноса.
- `autostop.sh` — крон */15: сносит кластер, прошедший дедлайн ИЛИ без дедлайн-файла (сирота).
  Переживает ребут homelab (detached-таймер up.sh — нет). Слой защиты трат, независимый от меня.
- `billing-kill/` — аппаратный потолок: бюджет $250 (exclude-credits) → Pub/Sub → functions(billing-kill)
  → отвязка billing от проекта. Учебная тревога пройдена 2026-06-12 (billing реально отвязался и
  был возвращён) — при срабатывании Google физически не сможет списывать.
- `apibudget/` — client-go тайминги: patch пода / create netpol / watch (слагаемые identity-шага)
- `kb/` — kube-burner v2.7.0: churn.yml (envelope, churnConfig/objects), netpol/ (официальный
  пример netpolLatency), prepull.yml (DaemonSet), templates/dummy.yml (болванка ≈ compute-классу)
- `headroom.sh` — in-place resize (GA 1.35): Deferred → balloon-delete → время применения

Репетиция на kind (кластер rehearsal, K8s 1.36): apibudget patch p50 2.0ms/watch 1.9ms/netpol 1.0ms;
churn-циклы и netpol-пример проходят; headroom: Deferred → 0.45s resize / 1.62s scheduler.

S1-smoke на GKE (cw, 3×e2-standard-2 spot, DPv2, K8s 1.36-gke, 2026-06-12): AR-pull 1.76GB на 3 ноды
через Private Google Access = 32s; NAT-pull busybox OK; apibudget churn=0 — patch p50 270ms/p99 652ms,
watch p50 273ms/p99 726ms, netpol p50 242ms/p99 566ms (реальный GKE CP — на 2 порядка выше kind).
**Инцидент:** `--enable-private-nodes` по умолчанию включает пустой master-authorized-networks →
TLS-timeout к CP; кластер провисел 4.5ч сломанным (~$0.77 впустую). Фикс — `--enable-dns-access` +
жёсткий TTL (выше). Данные: docs/results/data/1.7/s1-smoke.txt, s1-apibudget-churn0.csv.
