# CI на self-hosted runner (этот сервер)

CI neon-operator исполняется на **self-hosted GitHub Actions runner**, развёрнутом на этом сервере: job'ы
бегут на нашем железе, **GitHub-hosted-минуты не тратятся**. Это явный выбор (вместо платных hosted-раннеров
и вместо `act`). Матрица версий K8s — `K8s Matrix` (`.github/workflows/test-matrix.yml`), §10.

## Как это работает
- Раннер (`actions/runner`) развёрнут в `~/actions-runner`, зарегистрирован на репозитории
  `Sociopacific/neon-operator` и **опрашивает GitHub** на наличие поставленных в очередь job'ов.
- Когда workflow триггерится (push в репозиторий или ручной `workflow_dispatch`), GitHub ставит job'ы в
  очередь, и **раннер забирает их и исполняет здесь**. Код всё равно должен попасть на GitHub (раннеру нужен
  источник событий) — но вычисления идут на сервере, а не на hosted-раннере.
- `runs-on: [self-hosted, linux, x64]` во всех CI-workflow'ах направляет job'ы на этот раннер.

## Безопасность (важно для публичного репо)
Self-hosted runner на **публичном** репозитории — известный риск: код из форк-PR мог бы исполниться на
этом сервере (а для `pull_request` GitHub берёт определение workflow ИЗ форка — `if`-гард в базовой ветке
не спасёт). Поэтому защита — не на уровне условий, а на уровне триггеров и идентичности:

1. **Триггеры (вшито):** self-hosted-workflow'ы (`test-matrix.yml`, `lint.yml`) триггерятся **только на
   `push` + `workflow_dispatch`**, `test-e2e.yml` — только `workflow_dispatch`. **Ни один self-hosted
   workflow не триггерится на `pull_request`** → форк-PR никогда не попадает на раннер. `docker.yml`/
   `release.yml` остаются на **GitHub-hosted** (`ubuntu-latest`) и срабатывают только на push в main/теги —
   на сервере не исполняются. Доп. `if: github.repository == 'Sociopacific/neon-operator'` на self-hosted
   job'ах — defense-in-depth (не основной контроль).
2. **Идентичность раннера (КРИТИЧНО):** job исполняется ОТ ПОЛЬЗОВАТЕЛЯ сервиса раннера. Запускай его от
   **выделенного непривилегированного пользователя БЕЗ `sudo` и БЕЗ группы `docker`** (членство в `docker`
   = root: job смонтирует host `/` в контейнер). Для e2e/kind — **rootless Docker** или скоупленный сокет,
   а не общая группа `docker`. Передавай этого пользователя через `RUNNER_SVC_USER` (см. ниже). Текущий
   `sociopacific` — в `sudo`+`docker`, для раннера НЕ годится. Хост считать компрометируемым и изолировать
   от стенда/KVM.
3. **Настройка GitHub (обязательно, не «рекомендация»):** Settings → Actions → General → «Fork pull request
   workflows from outside collaborators» → **Require approval for all outside collaborators**.

> **Покрытие PR (осознанный компромисс):** ради «не тратить минуты» pre-merge CI на PR НЕ настроен (старый
> hosted `test.yml` удалён). Покрытие даёт **push** в ветку (матрица гоняется на раннере). Если нужен
> pre-merge-гейт без риска self-hosted — завести отдельный **hosted** (`ubuntu-latest`) workflow на
> `pull_request` (форки на hosted-инфре безопасны; для публичного репо hosted-минуты бесплатны).
> **Грабля на будущее:** прежде чем переносить `docker.yml`/`release.yml` на self-hosted (follow-up) —
> убедиться, что у них нет и не появится `pull_request`-триггера.

## Регистрация (требует registration-токен — секрет мейнтейнера)
Токен короткоживущий (~1 ч) и есть только у мейнтейнера. Получить:
- GitHub → репозиторий → **Settings → Actions → Runners → New self-hosted runner → Linux** → скопировать
  значение из `--token`; **или** через `gh` (если установлен и аутентифицирован админом репо):
  `gh api -X POST repos/Sociopacific/neon-operator/actions/runners/registration-token --jq .token`.

Затем (рекомендуется — от выделенного непривилегированного пользователя):
```bash
RUNNER_TOKEN=<токен> RUNNER_SVC_USER=<dedicated-unprivileged-user> hack/ci/setup-self-hosted-runner.sh
```
Скрипт регистрирует раннер (метки `self-hosted,linux,x64,neon-homelab`) и ставит его systemd-сервисом
(`svc.sh install <user>/start`) — переживает перезагрузку. Без `RUNNER_SVC_USER` сервис побежит от
вызвавшего пользователя (если он в `sudo`/`docker` — НЕ рекомендуется, см. «Безопасность»).

## Запуск CI
- **Push** в репозиторий → `K8s Matrix` (unit+envtest на 1.34/1.35/1.36) и `Lint` бегут автоматически на раннере.
- **Вручную:** вкладка Actions → выбрать workflow → «Run workflow»; или `gh workflow run "K8s Matrix"`.
- `K8s Matrix` НЕ использует `make test` (он сломан вложенными measure-модулями) — гоняет `go test`
  напрямую с `setup-envtest` per-версия; `KUBEBUILDER_ASSETS` обязан быть абсолютным (store по умолчанию
  у setup-envtest и есть абсолютный).

## e2e (P2.7)
`test-e2e.yml` уже на self-hosted и несёт ось версий kind (`v1.34/v1.35/v1.36`), но пока
`workflow_dispatch`-only и НЕ зелёный: полноценный e2e (стенд + own-built образы Neon, прокидывание
node-image в kind) — задача **P2.7**, которая включит push-триггер.

## Снятие раннера
```bash
cd ~/actions-runner && sudo ./svc.sh stop && sudo ./svc.sh uninstall
./config.sh remove --token <removal-token>   # removal-токен — оттуда же, где registration
```
