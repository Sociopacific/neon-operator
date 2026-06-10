# neon-build — own-build образов Neon из пина (задача 0.3)

Воспроизводимая сборка СВОИХ образов Neon из исходников (снимает заморозку публичных `neondatabase/*`, §2 RFC).

## Что это
- **`build.sh`** — собирает storage + compute образы из **составного пина** (см. `docs/upstream-pin.md`): источник — pin-worktree, применяет `patches/`, пушит в локальный registry, снимает digest'ы.
- **`patches/`** — наши build-патчи поверх апстрим-Neon (паттерн родной для Neon: `compute/patches/*.patch`).
  - `0001-drop-h3-pg-404.patch` — де-референсит h3-pg в дефолтном таргете: release-тарболы отдают 404 (supply-chain rot). h3/h3_pg не нужны; pgvector и прочие остаются.
    **Caveat:** патч убирает потребление h3 только в дефолтном таргете; 404-wget (стр.458) и стадия `extension-tests` (стр.1871) живы — `--target extension-tests` упрётся в 404 (нейтрализация — 0.3b, важно для 0.7).

## Использование
```bash
# нужны: pin-worktree (/home/sociopacific/neon-pin @ 8f60b04), docker+buildx, registry на :5000
bash hack/neon-build/build.sh
# дефолты: NEON_SRC=/home/sociopacific/neon-pin NEON_PIN=8f60b04 PG_VERSION=v17 REGISTRY=localhost:5000 TAG=8f60b04
```
Скрипт применяет build-патчи и **откатывает их на выходе** (pin-worktree остаётся чистым — канонический источник сверки 0.5).

## Статус (0.3a)
- storage-образ (`neon-storage:8f60b04`) — pageserver/safekeeper/proxy/storage_controller/storage_broker/endpoint_storage запускаются.
- compute-образ (`neon-compute-node-v17:8f60b04`) — PG 17.5 + pgvector 0.8.0 рабочий.
- digest'ы — в `docs/upstream-pin.md`. Пин: `8f60b04` (main HEAD 2026-05-25; факты заморозки — там же).

## Ограничения / follow-on (0.3b/c)
- Провенанс: текущие образы печатают `git-env:local` (собраны до харденинга). build.sh теперь прокидывает GIT_VERSION=пин + `--provenance=false --sbom=false` — вступит в силу при пересборке (0.3b); сейчас провенанс несут тег+digest.
- Тулчейн `build-tools:pinned` — мутабельный (известный digest в build.sh); self-build — 0.3b.
- Не герметично: нужна сеть (submodule update) + соседний июльский клон; оффлайн-bundle — 0.3b.
- PG-мажоры: только v17; v14/v15/v16 — 0.3b.
- Registry↔kind для стенда — вход 0.4.

## Апгрейд пина — `docs/upstream-pin.md` (RFC E.7): два типа бампа (монорепо / субмодульный с re-roll `compute/patches/*`).
