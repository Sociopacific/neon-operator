# neon-build — own-build образов Neon из пина (задачи 0.3a/0.3b)

Воспроизводимая сборка СВОИХ образов Neon из исходников (снимает заморозку публичных `neondatabase/*`, §2 RFC).

## Что это
- **`build.sh`** — полный раунд: self-build тулчейна `build-tools` (из in-repo Dockerfile, без
  мутабельного ghcr) → storage → compute по матрице PG-мажоров; применяет `patches/`, верифицирует
  провенанс **рантаймом** до push, пушит с repush-guard'ом, снимает digest'ы.
- **`bundle.sh`** — оффлайн-бандлы git-источников пина (монорепо + 4 PG-субмодуля + MANIFEST с
  процедурой восстановления) → `~/neon-bundles/<пин>/`.
- **`patches/`** — build-патчи поверх апстрим-Neon (паттерн родной для Neon: `compute/patches/*.patch`);
  применяются на время сборки, откатываются trap'ом:
  - `0001-drop-h3-pg-404.patch` — де-референсит h3-pg в дефолтном таргете (release-тарболы 404 —
    supply-chain rot; pgvector и прочие остаются);
  - `0003-ext-tests-drop-h3-pg.patch` — то же для `--target extension-tests` (раннер
    `test_extensions_upgrade.sh` всё ещё перечисляет h3 — вход 0.7).

## Использование
```bash
# нужны: pin-worktree (/home/sociopacific/neon-pin @ 8f60b04), docker+buildx, registry на :5000
bash hack/neon-build/build.sh
# дефолты: NEON_SRC=/home/sociopacific/neon-pin NEON_PIN=8f60b04…
#          PG_VERSIONS="v14 v15 v16 v17" REGISTRY=localhost:5000 TAG=8f60b04
# ручки:   REPUSH=1          — разрешить перезапись существующего тега (печатает чек-лист синхронизации)
#          CHECK_EXT_TESTS=1 — дополнительно собрать --target extension-tests (v17)
bash hack/neon-build/bundle.sh   # оффлайн-бандлы (OUT_DIR=~/neon-bundles/<пин>)
```

## Инварианты, которые скрипт держит сам
- pin-guard: HEAD worktree == NEON_PIN; TAG обязан начинаться с короткого sha пина.
- **Чистота worktree** до сборки (грязь = провенанс-ложь) и откат патчей на выходе (ошибки отката — громко).
- Патч, не ложащийся ни прямо, ни обратно ⇒ сгнил ⇒ red (re-roll по E.7).
- Провенанс рантаймом: `pageserver --version` → `git-env:<пин>`; `compute_ctl` → `build_tag:<тег>`;
  мажор PG каждого compute-образа (`postgres --version`). Grep бинаря запрещён (LLVM инлайнит короткие
  литералы фрагментами — урок 0.3b).
- Repush-guard: существующий тег без REPUSH=1 — отказ; не-404/200 ответы registry — fail-closed.
- Digest-синхронизация: registry ↔ `docs/upstream-pin.md` ↔ `test/e2e/e2e_suite_test.go`
  (defaultNeonDigest + defaultComputeDigests по мажорам) — гейт 0.4b-iii ассертит imageID.

## Статус (0.3b)
- 6 образов в registry под тегом пина: `build-tools`, `neon-storage`, `neon-compute-node-v{14..17}`;
  digest'ы — в `docs/upstream-pin.md`.
- Не полностью герметично: пересборка требует сети (apt/rustup/ext-тарболы/subzero) — git-слой покрыт
  бандлами; зеркало тарболов — вход 0.3c.

## Апгрейд пина — `docs/upstream-pin.md` (RFC E.7): два типа бампа (монорепо / субмодульный с re-roll `compute/patches/*`); конкретизация CI-джоба бампа — `docs/research/0.7-contract-ci.md`.
