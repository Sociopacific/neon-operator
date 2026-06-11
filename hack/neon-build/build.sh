#!/usr/bin/env bash
# 0.3a/0.3b — воспроизводимая own-build сборка образов Neon из ПИНА (RFC §2, E.7).
# 0.3b: self-build build-tools (никакого ghcr:pinned), полный матрикс PG-мажоров, GIT_VERSION=пин
# в провенанс всех бинарей (патч 0002 для compute), repush-guard (тег существует → REPUSH=1 +
# чек-лист digest-синхронизации), CHECK_EXT_TESTS=1 — проверка собираемости --target extension-tests
# (404-корень h3-pg де-референсится патчем 0003).
set -euo pipefail

NEON_SRC="${NEON_SRC:-/home/sociopacific/neon-pin}"   # pin-worktree (ветка pin @ 8f60b04)
NEON_PIN="${NEON_PIN:-8f60b04da47ffefe0e52bda2440134b42874eb75}"
PG_VERSIONS="${PG_VERSIONS:-v14 v15 v16 v17}"
REGISTRY="${REGISTRY:-localhost:5000}"
TAG="${TAG:-8f60b04}"                                 # короткий sha пина
REPUSH="${REPUSH:-0}"                                 # 1 = разрешить перезапись существующего тега
CHECK_EXT_TESTS="${CHECK_EXT_TESTS:-0}"               # 1 = собрать --target extension-tests (v17)
PATCHES_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/patches" && pwd)"

# L2-замок: build мутирует pin-worktree (патчи) и .git/modules (submodule update) — конкурентный
# читатель (сверка 0.5, bundle.sh) или вторая сборка видят несогласованное состояние (0.3c).
exec {pinlock}>/var/lock/neon-pin.lock
flock -w "${LOCK_WAIT:-1800}" "$pinlock" || { echo "ERROR: /var/lock/neon-pin.lock занят (конкурентная сборка/bundle?)"; exit 1; }

# pin source может быть git-worktree (тогда .git — файл-указатель, не директория)
git -C "$NEON_SRC" rev-parse --git-dir >/dev/null 2>&1 || { echo "ERROR: pin source not a git tree at $NEON_SRC (set NEON_SRC)"; exit 1; }
cd "$NEON_SRC"

HEAD_SHA="$(git rev-parse HEAD)"
echo "== pin source: $NEON_SRC @ $HEAD_SHA (expect $NEON_PIN) =="
[ "$HEAD_SHA" = "$NEON_PIN" ] || { echo "ERROR: worktree HEAD != pin"; exit 1; }
# TAG обязан соответствовать пину: env-переопределение NEON_PIN без TAG (сценарий бампа 0.7) иначе
# пушит бинари нового пина под тегом старого — провенанс-чеки самоссылочны и этого не поймают.
case "$TAG" in "${NEON_PIN:0:7}"*) ;; *) echo "ERROR: TAG=$TAG не соответствует NEON_PIN=${NEON_PIN:0:12}… (составной тег должен начинаться с короткого sha пина)"; exit 1;; esac
# Чистота worktree — несущая предпосылка провенанса: контекст сборки = содержимое дерева, а
# GIT_VERSION/BUILD_TAG штампуются из env безусловно — грязное дерево даёт образы, «честно»
# лгущие git-env:<пин>. Заодно ловит не откатившиеся патчи прошлого прерванного прогона.
DIRT="$(git status --porcelain --ignore-submodules=none)"
[ -z "$DIRT" ] || { echo "ERROR: pin worktree грязный (прерванный прогон? кандидат-патчи?):"; echo "$DIRT" | head -5; exit 1; }
# сеть + соседний клон нужны для git-источников; оффлайн-страховка — hack/neon-build/bundle.sh
git submodule update --init --recursive --quiet

# --- repush-guard (вход 0.4b-iii): тег мутабелен, узлы кэшируют IfNotPresent — молчаливая
# --- перезапись расщепляет registry/узлы/upstream-pin.md/e2e при зелёных гейтах.
tag_exists() { # repo tag → 0=есть, 1=нет; любой иной ответ registry — fail-closed (exit).
  # Accept ДОЛЖЕН покрывать и OCI, и docker-типы: registry отвечает 404 MANIFEST_UNKNOWN, если
  # хранимый media-type не входит в Accept (docker 29+/containerd-store пушит OCI) — guard с одним
  # docker-v2 типом тихо проваливался в fail-open (найдено по логам registry, 0.3b). Различаем
  # коды явно: «не-404 ошибка = тега нет» — тот же fail-open класс (5xx/auth/redirect).
  local code
  code="$(curl -s -o /dev/null -w '%{http_code}' \
    -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
    "http://${REGISTRY}/v2/$1/manifests/$2" 2>/dev/null)" || code=000
  case "$code" in
    200) return 0 ;;
    404) return 1 ;;
    *) echo "ERROR: registry ответил '$code' на manifests/$1:$2 — guard отказывается гадать (fail-closed)" >&2; exit 1 ;;
  esac
}
guarded_push() { # imageref repo
  local ref="$1" repo="$2"
  if tag_exists "$repo" "$TAG"; then
    if [ "$REPUSH" != "1" ]; then
      echo "ERROR: $repo:$TAG уже в registry — перезапись запрещена (digest-ловушка)." >&2
      echo "       Если ребилд намеренный: REPUSH=1 $0 — и пройди чек-лист синхронизации." >&2
      exit 1
    fi
    echo "  REPUSH=1: перезаписываю $repo:$TAG"
    REPUSHED=1
  fi
  docker push "$ref"
}
REPUSHED=0

# Применённые build-патчи откатываются на выходе — pin-worktree остаётся чистым (канонический источник сверки 0.5)
APPLIED=()
cleanup() {
  for p in "${APPLIED[@]:-}"; do
    [ -n "$p" ] || continue
    if git apply -R "$p" 2>/dev/null; then echo "  reverted $(basename "$p")"
    else echo "WARNING: НЕ откатился $(basename "$p") — worktree остался грязным, следующий прогон откажет на чистоте" >&2
    fi
  done
}
trap cleanup EXIT

echo "== apply build-патчи (откат по trap) =="
for p in "$PATCHES_DIR"/*.patch; do
  [ -e "$p" ] || continue
  if git apply --check "$p" 2>/dev/null; then
    git apply "$p"; APPLIED+=("$p"); echo "  applied $(basename "$p")"
  elif git apply -R --check "$p" 2>/dev/null; then
    # уже применён — на чистом worktree (ассерт выше) недостижимо; оставлено как диагностика
    echo "  skip $(basename "$p") (уже применён)"
  else
    echo "ERROR: $(basename "$p") не ложится ни прямо, ни обратно — патч сгнил (re-roll, E.7)" >&2; exit 1
  fi
done

# --- 1. build-tools: self-build из in-repo Dockerfile (базы debian запинены по digest в самом файле).
# --- Убирает зависимость от мутабельного ghcr.io/neondatabase/build-tools:pinned.
BUILD_TOOLS_REF="$REGISTRY/build-tools:$TAG"
echo "== build build-tools (self-build) -> $BUILD_TOOLS_REF =="
docker build --provenance=false --sbom=false -f build-tools/Dockerfile \
  --target build_tools -t "$BUILD_TOOLS_REF" .

# --- 2. storage: от self-built тулчейна; GIT_VERSION=пин → sha в --version бинарей (ARG в Dockerfile:78)
# --provenance=false --sbom=false → стабильный config-digest (без buildx-attestation-метадаты)
echo "== build storage image -> $REGISTRY/neon-storage:$TAG =="
docker build --provenance=false --sbom=false -f Dockerfile \
  --build-arg REPOSITORY="$REGISTRY" --build-arg IMAGE=build-tools --build-arg TAG="$TAG" \
  --build-arg GIT_VERSION="$NEON_PIN" \
  -t "$REGISTRY/neon-storage:$TAG" .

# --- 3. compute по матрице PG-мажоров (EXTENSIONS=all; h3-pg de-referenced патчем 0001).
# --- Провенанс compute по дизайну апстрима — BUILD_TAG (option_env в compute_tools);
# --- GIT_VERSION compute-Dockerfile не знает. Dockerfile самодостаточен, build-tools не нужен.
for pgv in $PG_VERSIONS; do
  echo "== build compute image ($pgv) -> $REGISTRY/neon-compute-node-${pgv}:$TAG =="
  docker build --provenance=false --sbom=false -f compute/compute-node.Dockerfile \
    --build-arg PG_VERSION="$pgv" --build-arg BUILD_TAG="$TAG" --build-arg EXTENSIONS=all \
    -t "$REGISTRY/neon-compute-node-${pgv}:$TAG" .
done

# --- 4. extension-tests собираемость (404-корень нейтрализован патчем 0003; важно для 0.7)
if [ "$CHECK_EXT_TESTS" = "1" ]; then
  echo "== check: --target extension-tests (v17) builds =="
  docker build --provenance=false --sbom=false -f compute/compute-node.Dockerfile \
    --target extension-tests \
    --build-arg PG_VERSION=v17 --build-arg BUILD_TAG="$TAG" \
    -t "neon-extension-tests-v17:check" .
  echo "  extension-tests OK"
fi

# --- 5. сторожевая верификация провенанса (ДО push) — строго РАНТАЙМОМ, не grep'ом бинаря:
# --- короткие литералы (≤8 байт, как "8f60b04") LLVM инлайнит фрагментами в иммедиаты инструкций,
# --- и grep по непрерывной строке слеп (ложный «брак» стоил двух лишних раундов сборки 0.3b).
echo "== verify provenance (runtime) =="
docker run --rm --entrypoint /usr/local/bin/pageserver "$REGISTRY/neon-storage:$TAG" --version 2>/dev/null \
  | grep -q "git-env:$NEON_PIN" \
  || { echo "ERROR: pageserver --version не печатает git-env:$NEON_PIN" >&2; exit 1; }
echo "  storage: GIT_VERSION=$NEON_PIN OK"
for pgv in $PG_VERSIONS; do
  timeout 30 docker run --rm --entrypoint sh "$REGISTRY/neon-compute-node-${pgv}:$TAG" -c \
    "/usr/local/bin/compute_ctl --compute-id x --control-plane-uri http://127.0.0.1:1 \
       --pgdata /tmp/p --connstr postgresql://x@localhost/x --pgbin /bin/true 2>&1 \
     | grep -m1 -q 'build_tag: $TAG'" \
    || { echo "ERROR: compute_ctl ($pgv) не логирует build_tag: $TAG на старте" >&2; exit 1; }
  # мажор PG — единственное, чем образы матрицы отличаются; build_tag мажор-инвариантен,
  # перепутанная маркировка (тег v16, payload v15) без этого чека уезжает в registry молча
  docker run --rm --entrypoint /usr/local/bin/postgres "$REGISTRY/neon-compute-node-${pgv}:$TAG" --version \
    | grep -q "PostgreSQL) ${pgv#v}\." \
    || { echo "ERROR: образ ${pgv} несёт чужой мажор PG: $(docker run --rm --entrypoint /usr/local/bin/postgres "$REGISTRY/neon-compute-node-${pgv}:$TAG" --version 2>/dev/null)" >&2; exit 1; }
  echo "  compute $pgv: BUILD_TAG=$TAG, PG major ${pgv#v} OK"
done

# --- 6. push (с guard'ом) ---
echo "== push -> $REGISTRY =="
guarded_push "$BUILD_TOOLS_REF" "build-tools"
guarded_push "$REGISTRY/neon-storage:$TAG" "neon-storage"
for pgv in $PG_VERSIONS; do
  guarded_push "$REGISTRY/neon-compute-node-${pgv}:$TAG" "neon-compute-node-${pgv}"
done

echo "== digests =="
for repo in build-tools neon-storage $(for pgv in $PG_VERSIONS; do echo "neon-compute-node-${pgv}"; done); do
  echo "  $repo: $(docker inspect --format='{{index .RepoDigests 0}}' "$REGISTRY/$repo:$TAG" 2>/dev/null || echo '?')"
done

if [ "$REPUSHED" = "1" ]; then
  cat <<'EOF'
== ВНИМАНИЕ: перезаписан существующий тег — ОБЯЗАТЕЛЬНЫЙ чек-лист синхронизации ==
  1) docs/upstream-pin.md — обновить digest-таблицу own-build образов
  2) test/e2e/e2e_suite_test.go — defaultNeonDigest / defaultComputeDigest
  3) узлы кэшируют старый образ (IfNotPresent): reset стенда (hack/stand/down.sh && up.sh)
     или crictl rmi на узлах; гейт 0.4b-iii намеренно падает digest-ассертом до этого
  4) прогнать make test-e2e-stand (после reset) и make test-e2e
EOF
fi
echo "== done =="
