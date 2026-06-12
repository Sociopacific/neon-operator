# 1.7/D.18 — облачная неделя (GKE). План: docs/plans/1.7.md

- `env.sh` — параметры (проект/регион/цены/образы); `up.sh N [dpv2|calico]` / `down.sh [--all]` —
  сессионный кластер (Spot, приватные ноды, NAT), леджер node-hours в out/ledger.csv
- `watchdog.sh` — крон */30: кластер старше 8ч → снос (слой «в» контроля трат)
- `billing-kill/` — стоп-кран: бюджет $250 (exclude-credits) → Pub/Sub → functions(billing-kill) →
  отвязка billing. Учебная тревога пройдена 2026-06-12 (billing реально отвязался и был возвращён)
- `apibudget/` — client-go тайминги: patch пода / create netpol / watch (слагаемые identity-шага)
- `kb/` — kube-burner v2.7.0: churn.yml (envelope, churnConfig/objects), netpol/ (официальный
  пример netpolLatency), prepull.yml (DaemonSet), templates/dummy.yml (болванка ≈ compute-классу)
- `headroom.sh` — in-place resize (GA 1.35): Deferred → balloon-delete → время применения

Репетиция на kind (кластер rehearsal, K8s 1.36): apibudget patch p50 2.0ms/watch 1.9ms/netpol 1.0ms;
churn-циклы и netpol-пример проходят; headroom: Deferred → 0.45s resize / 1.62s scheduler.
