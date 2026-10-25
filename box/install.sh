#!/usr/bin/env bash
# Runs on the box as the user. Idempotent.
set -euo pipefail
source ~/.config/egdir/env 2>/dev/null || true
mkdir -p ~/projects ~/.local/bin ~/.claude ~/.config/systemd/user

# Toolchain manager and Claude Code
command -v mise >/dev/null || curl -fsSL https://mise.run | sh
command -v claude >/dev/null || [ -x ~/.local/bin/claude ] || curl -fsSL https://claude.ai/install.sh | bash

# Shell: path, mise, and the egdir env (which carries the Claude and gh tokens)
grep -q 'config/egdir/env' ~/.bashrc || cat >> ~/.bashrc <<'RC'
export PATH="$HOME/.local/bin:$PATH"
[ -f "$HOME/.config/egdir/env" ] && source "$HOME/.config/egdir/env"
eval "$("$HOME/.local/bin/mise" activate bash)"
RC

# git and gh
[ -n "${GIT_AUTHOR_NAME:-}" ] && git config --global user.name "$GIT_AUTHOR_NAME"
[ -n "${GIT_AUTHOR_EMAIL:-}" ] && git config --global user.email "$GIT_AUTHOR_EMAIL"
git config --global init.defaultBranch main
if [ -n "${GH_TOKEN:-}" ]; then
  gh auth status >/dev/null 2>&1 || echo "$GH_TOKEN" | gh auth login --with-token
  gh auth setup-git
fi

# tmux, Claude settings, hook, helpers
cp ~/.egdir/tmux.conf ~/.tmux.conf
[ -e ~/.claude/settings.json ] || cp ~/.egdir/claude/settings.json ~/.claude/settings.json
install -m 755 ~/.egdir/egdir-notify ~/.egdir/egdir-new ~/.local/bin/

# A tmux server that outlives every login
cp ~/.egdir/egdir-tmux.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now egdir-tmux.service

echo "egdir ready: $(~/.local/bin/claude --version 2>/dev/null || echo 'claude not on PATH yet, open a new shell')"
