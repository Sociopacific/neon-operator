#!/usr/bin/env bash
# 0.3b — оффлайн-артефакт пина: git-bundle монорепо + PG-субмодулей (составной пин, RFC E.7).
# Покрывает GIT-источники сборки (github может закрыть/выпилить репозитории — §2: апстрим заморожен);
# сетевые тарболы расширений compute НЕ вендорятся (вне периметра 0.3b).
# Восстановление описано в MANIFEST рядом с бандлами.
set -euo pipefail

NEON_SRC="${NEON_SRC:-/home/sociopacific/neon-pin}"
NEON_PIN="${NEON_PIN:-8f60b04da47ffefe0e52bda2440134b42874eb75}"
OUT_DIR="${OUT_DIR:-$HOME/neon-bundles/${NEON_PIN:0:7}}"

# L2-замок — общий с build.sh (оба трогают worktree/.git/modules; 0.3c)
exec {pinlock}>/var/lock/neon-pin.lock
flock -w "${LOCK_WAIT:-1800}" "$pinlock" || { echo "ERROR: /var/lock/neon-pin.lock занят"; exit 1; }

git -C "$NEON_SRC" rev-parse --git-dir >/dev/null 2>&1 || { echo "ERROR: pin source not a git tree at $NEON_SRC"; exit 1; }
HEAD_SHA="$(git -C "$NEON_SRC" rev-parse HEAD)"
[ "$HEAD_SHA" = "$NEON_PIN" ] || { echo "ERROR: worktree HEAD != pin ($HEAD_SHA)"; exit 1; }
git -C "$NEON_SRC" submodule update --init --recursive --quiet

mkdir -p "$OUT_DIR"
echo "== bundling monorepo @ $NEON_PIN -> $OUT_DIR =="
# bundle требует ref (голый sha даёт «empty bundle»); HEAD worktree == пин (проверено выше)
git -C "$NEON_SRC" bundle create "$OUT_DIR/neon-monorepo.bundle" HEAD

MANIFEST="$OUT_DIR/MANIFEST.txt"
{
  echo "# Составной пин $NEON_PIN ($(date -u +%Y-%m-%dT%H:%M:%SZ))"
  echo "monorepo neon-monorepo.bundle $NEON_PIN"
  if [ "$(git -C "$NEON_SRC" rev-parse --is-shallow-repository)" = "true" ]; then
    echo "# ВНИМАНИЕ: источник — shallow-клон ($(git -C "$NEON_SRC" rev-list --count HEAD) коммитов):"
    echo "# бандл несёт срез истории — для сборки пина достаточно (checkout+build работают,"
    echo "# GIT_VERSION передаётся сборке явно), глубокая история git недоступна."
  fi
} > "$MANIFEST"

git -C "$NEON_SRC" submodule status | while read -r _ path _; do
  name="$(basename "$path")"
  # Эталон — gitlink из дерева коммита (ls-tree), НЕ HEAD субмодуля: сравнение HEAD с выводом
  # submodule status тавтологично (оба — текущий checkout) и не ловит дрейфнувший субмодуль.
  gitlink="$(git -C "$NEON_SRC" ls-tree HEAD -- "$path" | awk '{print $3}')"
  [ -n "$gitlink" ] || { echo "ERROR: gitlink для $path не найден в HEAD"; exit 1; }
  echo "== bundling submodule $path @ $gitlink =="
  [ "$(git -C "$NEON_SRC/$path" rev-parse HEAD)" = "$gitlink" ] || { echo "ERROR: $path checkout != gitlink $gitlink (дрейф субмодуля)"; exit 1; }
  git -C "$NEON_SRC/$path" bundle create "$OUT_DIR/${name}.bundle" HEAD
  echo "submodule:$path ${name}.bundle $gitlink" >> "$MANIFEST"
done

cat >> "$MANIFEST" <<'EOF'

# Восстановление (оффлайн):
#   git clone neon-monorepo.bundle neon && cd neon && git checkout <pin-sha>
#   для каждого submodule:<path> <file>.bundle <sha>:
#     git clone <file>.bundle <path>-src
#     git -C <path>-src checkout <sha>
#     rm -rf <path> && cp -r <path>-src <path>   # или: git submodule init && git config submodule.<path>.url <file>.bundle && git submodule update
# Сетевые зависимости сборки (apt, rustup, ext-тарболы compute) бандлом НЕ покрываются.
EOF

echo "== verify: restore from bundle into tmp =="
TMP="$(mktemp -d)"
git clone -q "$OUT_DIR/neon-monorepo.bundle" "$TMP/neon"
git -C "$TMP/neon" checkout -q "$NEON_PIN"
[ "$(git -C "$TMP/neon" rev-parse HEAD)" = "$NEON_PIN" ] || { echo "ERROR: restored HEAD mismatch"; exit 1; }
while read -r _ path _; do
  name="$(basename "$path")"
  gitlink="$(git -C "$NEON_SRC" ls-tree HEAD -- "$path" | awk '{print $3}')"
  git clone -q "$OUT_DIR/${name}.bundle" "$TMP/$name"
  [ "$(git -C "$TMP/$name" rev-parse "$gitlink^{commit}")" = "$gitlink" ] || { echo "ERROR: $name bundle lacks gitlink $gitlink"; exit 1; }
done < <(git -C "$NEON_SRC" submodule status)
rm -rf "$TMP"
echo "  restore OK"

echo "== done: $(ls -sh "$OUT_DIR" | tail -n +2 | awk '{print $2, "("$1")"}' | tr '\n' ' ')"
echo "   manifest: $MANIFEST"
