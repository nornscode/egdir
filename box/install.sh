#!/usr/bin/env bash
# Runs on the box as the user, from the ~/.egdir checkout. Idempotent; never restarts tmux.
set -euo pipefail
ROOT=~/.egdir
source ~/.config/egdir/env 2>/dev/null || true
export PATH="$HOME/.local/bin:$PATH"
mkdir -p ~/projects ~/.local/bin ~/.local/share/man/man1 ~/.local/state/egdir/events ~/.claude ~/.config/systemd/user

# Toolchain manager, uv, Claude Code
command -v mise >/dev/null || curl -fsSL https://mise.run | sh
command -v uv >/dev/null || curl -LsSf https://astral.sh/uv/install.sh | sh
command -v claude >/dev/null || curl -fsSL https://claude.ai/install.sh | bash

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

# The CLI, live from the checkout, with its man page and the agent guide
ln -sfn "$ROOT/box/egdir" ~/.local/bin/egdir
install -m 755 "$ROOT/box/egdir-notify" ~/.local/bin/egdir-notify
command -v help2man >/dev/null && help2man --no-info --name 'one cloud dev box for agents' \
  --output ~/.local/share/man/man1/egdir.1 egdir || true

# Every Claude session on the box reads ~/.claude/CLAUDE.md; keep the egdir section current.
start='<!-- egdir:start -->'; end='<!-- egdir:end -->'
touch ~/.claude/CLAUDE.md
if grep -q "$start" ~/.claude/CLAUDE.md; then
  awk -v s="$start" -v e="$end" -v f="$ROOT/AGENTS.md" '
    $0==s {print; while ((getline l < f) > 0) print l; skip=1; next}
    $0==e {skip=0}
    !skip' ~/.claude/CLAUDE.md > ~/.claude/CLAUDE.md.new && mv ~/.claude/CLAUDE.md.new ~/.claude/CLAUDE.md
else
  { echo "$start"; cat "$ROOT/AGENTS.md"; echo "$end"; } >> ~/.claude/CLAUDE.md
fi

# tmux and Claude settings
cp "$ROOT/box/tmux.conf" ~/.tmux.conf
tmux source-file ~/.tmux.conf 2>/dev/null || true
# First install copies the whole file; afterwards only egdir's hooks are kept current, the rest is yours.
if [ -e ~/.claude/settings.json ]; then
  python3 - "$ROOT/box/claude/settings.json" ~/.claude/settings.json <<'PY'
import json, sys
shipped, path = sys.argv[1:]
hooks = json.load(open(shipped))["hooks"]
try:
    settings = json.load(open(path))
except ValueError:
    sys.exit(f"{path} is not valid JSON; egdir's hooks were not added")
merged = {**settings, "hooks": {**settings.get("hooks", {}), **hooks}}
if merged != settings:
    json.dump(merged, open(path, "w"), indent=2)
    open(path, "a").write("\n")
PY
else
  cp "$ROOT/box/claude/settings.json" ~/.claude/settings.json
fi

# A tmux server that outlives every login. Enable, start if stopped, never restart.
cp "$ROOT/box/egdir-tmux.service" ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable egdir-tmux.service >/dev/null
systemctl --user is-active egdir-tmux.service >/dev/null || systemctl --user start egdir-tmux.service

# Fulla's host worker: her tools for this box, served under the name egdir. Needs gh logged in (private repo).
if [ -n "${NORNS_API_KEY:-}" ] && gh auth status >/dev/null 2>&1; then
  if [ -d ~/.fulla/.git ]; then git -C ~/.fulla pull --ff-only -q; else gh repo clone nornscode/fulla ~/.fulla -- -q; fi
  (cd ~/.fulla && uv sync -q && uv run fulla-host install --host egdir \
     --norns-url "${NORNS_URL:?}" --norns-api-key "$NORNS_API_KEY" --fulla-url "${FULLA_URL:?}" \
     --tmux-sessions main --shell)
fi

gh auth status >/dev/null 2>&1 || echo "gh is not logged in: run 'gh auth login' here, then 'egdir apply' to add fulla-host"
echo "egdir $(egdir --version | cut -d' ' -f2) ready. Try: egdir doctor; egdir llms"
