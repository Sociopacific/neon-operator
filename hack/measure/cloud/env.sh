# 1.7/D.18 — общие параметры облачной недели. Источник решений: docs/plans/1.7.md.
export PATH="$HOME/.local/bin:$PATH"
export PROJECT=project-f8d19f43-fb95-4527-b33
export REGION=us-central1
export ZONE=us-central1-a
export NODE_LOCATIONS=us-central1-a,us-central1-b,us-central1-c
export AR=us-central1-docker.pkg.dev/$PROJECT/neon
export CHANNEL=rapid
export MACHINE=${MACHINE:-e2-standard-2}
# pd-standard (HDD): болванкам диск не нужен, считается против DISKS_TOTAL_GB=4096, а не SSD_TOTAL_GB=500
export DISK="--disk-type=pd-standard --disk-size=32"
export DISK_GB_PER_NODE=32
# имена кластеров: cw (норма, DPv2) / cw-calico (деградационная точка, iptables)
export CLUSTER=${CLUSTER:-cw}
# подовая болванка ≈ классу compute (prepull обнуляет pull) — см. research §1.7 п.1
export DUMMY_IMAGE=${DUMMY_IMAGE:-$AR/neon-compute-node-v17:8f60b04}   # репетиция kind: DUMMY_IMAGE=busybox
# цены spot us-central1 (проверены 2026-06-12, vantage/cloudprice) — для посессионного учёта
export PRICE_E2S2=0.0335 PRICE_E2S4=0.067
export LEDGER=$(dirname "${BASH_SOURCE[0]}")/out/ledger.csv
export KUBECONFIG=$HOME/.kube/cloudweek   # отдельный от kind/tlc kubeconfig
