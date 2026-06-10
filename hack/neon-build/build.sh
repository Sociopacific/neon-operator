#!/usr/bin/env bash
# 0.3a — воспроизводимая own-build сборка образов Neon из ПИНА (RFC §2, E.7).
# Адаптировано из архивного P0.4-рецепта: перенацелено на составной пин 8f60b04 (см. docs/upstream-pin.md),
# источник — pin-worktree, push в локальный registry, build-патч (h3-pg 404) ревизован под пин.
set -euo pipefail

NEON_SRC="${NEON_SRC:-/home/sociopacific/neon-pin}"   # pin-worktree (ветка pin @ 8f60b04)
NEON_PIN="${NEON_PIN:-8f60b04da47ffefe0e52bda2440134b42874eb75}"
PG_VERSION="${PG_VERSION:-v17}"
REGISTRY="${REGISTRY:-localhost:5000}"
TAG="${TAG:-8f60b04}"                                 # короткий sha пина
PATCHES_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/patches" && pwd)"

# pin source может быть git-worktree (тогда .git — файл-указатель, не директория)
git -C "$NEON_SRC" rev-parse --git-dir >/dev/null 2>&1 || { echo "ERROR: pin source not a git tree at $NEON_SRC (set NEON_SRC)"; exit 1; }
cd "$NEON_SRC"

HEAD_SHA="$(git rev-parse HEAD)"
echo "== pin source: $NEON_SRC @ $HEAD_SHA (expect $NEON_PIN) =="
[ "$HEAD_SHA" = "$NEON_PIN" ] || { echo "ERROR: worktree HEAD != pin"; exit 1; }
# 0.3b сделает оффлайн-герметичной; пока требует сеть + соседний июльский клон (gitdir субмодулей)
git submodule update --init --recursive --quiet

# build-tools мутабельный :pinned (может уехать у Databricks). Известный digest пина:
#   sha256:07e617fce699ae4d2fd9b6c46ee2583340fbce4a98c4cedccf04f12d30e63a62
# Пиннинг требует правки FROM в Dockerfile (REPOSITORY/IMAGE/TAG, стр.5-7) → 0.3b (self-build тулчейна).

# Применённые build-патчи откатываются на выходе — pin-worktree остаётся чистым (канонический источник сверки 0.5)
APPLIED=()
cleanup() { for p in "${APPLIED[@]:-}"; do [ -n "$p" ] && git apply -R "$p" 2>/dev/null && echo "  reverted $(basename "$p")"; done; }
trap cleanup EXIT

echo "== apply build-патчи (идемпотентно; откат по trap) =="
for p in "$PATCHES_DIR"/*.patch; do
  [ -e "$p" ] || continue
  if git apply --check "$p" 2>/dev/null; then
    git apply "$p"; APPLIED+=("$p"); echo "  applied $(basename "$p")"
  else
    echo "  skip $(basename "$p") (уже применён или не нужен)"
  fi
done
# ВНИМАНИЕ: патч де-референсит h3-pg только в дефолтном таргете; 404-wget (стр.458) и стадия
# extension-tests (стр.1871) живы — сборка с --target extension-tests упрётся в 404 (важно для 0.7).

# --provenance=false --sbom=false → стабильный config-digest (без buildx-attestation-метадаты,
# меняющейся от сборки к сборке); GIT_VERSION прокидывается для провенанса в --version бинарей
# --provenance=false --sbom=false → стабильный config-digest (без buildx-attestation-метадаты,
# меняющейся от сборки к сборке). GIT_VERSION=пин (ARG в Dockerfile:78) → sha в --version бинарей.
echo "== build storage image -> $REGISTRY/neon-storage:$TAG =="
docker build --provenance=false --sbom=false -f Dockerfile \
  --build-arg GIT_VERSION="$NEON_PIN" \
  -t "$REGISTRY/neon-storage:$TAG" .

echo "== build compute image (EXTENSIONS=all; h3-pg dropped by patch) -> $REGISTRY/neon-compute-node-${PG_VERSION}:$TAG =="
docker build --provenance=false --sbom=false -f compute/compute-node.Dockerfile \
  --build-arg PG_VERSION="$PG_VERSION" --build-arg BUILD_TAG="$TAG" --build-arg EXTENSIONS=all \
  -t "$REGISTRY/neon-compute-node-${PG_VERSION}:$TAG" .

echo "== push -> $REGISTRY =="
docker push "$REGISTRY/neon-storage:$TAG"
docker push "$REGISTRY/neon-compute-node-${PG_VERSION}:$TAG"

echo "== digests =="
docker manifest inspect "$REGISTRY/neon-storage:$TAG" >/dev/null 2>&1 && \
  echo "  storage:  $(docker inspect --format='{{index .RepoDigests 0}}' "$REGISTRY/neon-storage:$TAG" 2>/dev/null)"
echo "  compute:  $(docker inspect --format='{{index .RepoDigests 0}}' "$REGISTRY/neon-compute-node-${PG_VERSION}:$TAG" 2>/dev/null)"
echo "== done: neon-storage:$TAG + neon-compute-node-${PG_VERSION}:$TAG =="
