#!/usr/bin/env bash
# Register and install the GitHub Actions self-hosted runner for neon-operator on THIS server, so CI
# (the K8s matrix, lint, e2e) runs here and spends no GitHub-hosted minutes. See docs/ci-self-hosted.md.
#
# A short-lived REGISTRATION TOKEN is required (it is a repo secret — only the maintainer can mint it):
#   GitHub repo -> Settings -> Actions -> Runners -> "New self-hosted runner" -> Linux  (copy the --token),
# or, with the gh CLI authenticated as a repo admin:
#   gh api -X POST repos/Sociopacific/neon-operator/actions/runners/registration-token --jq .token
#
# Usage:
#   RUNNER_TOKEN=<registration-token> hack/ci/setup-self-hosted-runner.sh [repo-url]
#
# Idempotent: re-running re-registers the same runner (--replace). Removal:
#   cd "$RUNNER_DIR" && sudo ./svc.sh stop && sudo ./svc.sh uninstall && \
#     ./config.sh remove --token <removal-token>
set -euo pipefail

REPO_URL="${1:-https://github.com/Sociopacific/neon-operator}"
RUNNER_DIR="${RUNNER_DIR:-$HOME/actions-runner}"
RUNNER_LABELS="${RUNNER_LABELS:-self-hosted,linux,x64,neon-homelab}"
RUNNER_NAME="${RUNNER_NAME:-$(hostname)-neon}"
# SECURITY: the runner executes job code AS THIS SERVICE USER. Do NOT use an account that is in `sudo`
# or `docker` (docker-group == root-equivalent: a job could mount host / into a container). Strongly
# prefer a dedicated unprivileged user with no sudo and rootless Docker. Set RUNNER_SVC_USER to that
# account; svc.sh then installs the systemd service to run as it. Empty == the (privileged) invoking
# user, which is NOT recommended on a public repo.
RUNNER_SVC_USER="${RUNNER_SVC_USER:-}"

: "${RUNNER_TOKEN:?set RUNNER_TOKEN to a repo registration token (Settings -> Actions -> Runners -> New)}"

if [ ! -x "$RUNNER_DIR/config.sh" ]; then
  echo "error: runner not staged at $RUNNER_DIR (expected config.sh). Download actions/runner there first." >&2
  exit 1
fi

cd "$RUNNER_DIR"

# Register (or re-register) this server as a runner for the repo.
./config.sh --unattended \
  --url "$REPO_URL" \
  --token "$RUNNER_TOKEN" \
  --labels "$RUNNER_LABELS" \
  --name "$RUNNER_NAME" \
  --replace

# Install + start as a systemd service so it survives reboots and runs detached. Needs sudo. When
# RUNNER_SVC_USER is set, the service runs as that (dedicated, unprivileged) account instead of the
# invoker — strongly recommended on a public repo.
sudo ./svc.sh install ${RUNNER_SVC_USER:+"$RUNNER_SVC_USER"}
sudo ./svc.sh start
sudo ./svc.sh status || true

cat <<EOF

Runner registered: name=$RUNNER_NAME labels=$RUNNER_LABELS repo=$REPO_URL
Service user: ${RUNNER_SVC_USER:-<invoking user — NOT recommended if it has sudo/docker>}

Next:
  - SECURITY (public repo): the self-hosted workflows trigger only on push/workflow_dispatch (never on
    pull_request), so fork PRs cannot run here; docker.yml/release.yml stay on GitHub-hosted runners.
    ALSO set GitHub -> Settings -> Actions -> General -> "Fork pull request workflows from outside
    collaborators" -> "Require approval for all outside collaborators". Treat this host as
    compromisable: run the runner as a dedicated unprivileged user (RUNNER_SVC_USER), NOT one in
    sudo/docker; for the e2e/kind jobs prefer rootless Docker or a scoped socket over blanket docker-group.
  - Pushes must reach $REPO_URL (the runner polls GitHub for queued jobs).
  - Trigger a run: push to the repo, or dispatch a workflow from the Actions tab / 'gh workflow run'.
EOF
