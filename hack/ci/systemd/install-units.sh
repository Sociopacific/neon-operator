#!/usr/bin/env bash
# 0.3c — установка/обновление user-юнитов CI (linger уже включён на хосте — юниты живут без сессии).
set -euo pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
mkdir -p "$HOME/.config/systemd/user"
for u in "$DIR"/neon-*.service "$DIR"/neon-*.timer; do
  ln -sf "$u" "$HOME/.config/systemd/user/$(basename "$u")"
done
systemctl --user daemon-reload
systemctl --user enable --now neon-pin-sync.timer neon-contract.timer neon-gate.timer neon-gc.timer
echo "Installed. Timers:"; systemctl --user list-timers 'neon-*' --no-pager
echo "On-demand build: systemctl --user start neon-build.service"
