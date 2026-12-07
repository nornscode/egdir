#!/usr/bin/env bash
# Runs on the box as the user, from the ~/.egdir checkout. Idempotent; never restarts tmux.
set -euo pipefail
ROOT=~/.egdir
source ~/.config/egdir/env 2>/dev/null || true
export PATH="$HOME/.local/bin:$PATH"
mkdir -p ~/projects ~/.local/bin ~/.local/share/man/man1 ~/.local/state/egdir/events ~/.claude ~/.config/systemd/user

# Toolchain manager, uv, Claude Code, and gh when the package manager did not provide it
command -v mise >/dev/null || curl -fsSL https://mise.run | sh
command -v uv >/dev/null || curl -LsSf https://astral.sh/uv/install.sh | sh
command -v claude >/dev/null || curl -fsSL https://claude.ai/install.sh | bash
if ! command -v gh >/dev/null; then
  gh_version=$(curl -fsSL https://api.github.com/repos/cli/cli/releases/latest | python3 -c 'import json, sys; print(json.load(sys.stdin)["tag_name"].lstrip("v"))')
  case "$(uname -m)" in x86_64) gh_arch=amd64 ;; aarch64|arm64) gh_arch=arm64 ;; *) gh_arch= ;; esac
  if [ -n "$gh_arch" ]; then
    gh_tmp=$(mktemp -d)
    curl -fsSL "https://github.com/cli/cli/releases/download/v${gh_version}/gh_${gh_version}_linux_${gh_arch}.tar.gz" | tar -xz -C "$gh_tmp"
    install -m 755 "$gh_tmp/gh_${gh_version}_linux_${gh_arch}/bin/gh" ~/.local/bin/gh
    rm -rf "$gh_tmp"
  fi
fi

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
# eg, the agent harness (supervisor, CLI, TUI). Built from this checkout when Go is here.
if command -v go >/dev/null 2>&1; then
  (cd "$ROOT" && go build -o ~/.local/bin/eg ./cmd/eg) || echo "warning: eg did not build" >&2
  # Codex and rude, where they are used, report their state through hooks eg installs
  # (Codex's pre-trusted, so a Codex launched with a brief does not stop to ask).
  if [ -d "${CODEX_HOME:-$HOME/.codex}" ] || [ -d ~/.rude ]; then
    ~/.local/bin/eg hooks >/dev/null || echo "warning: eg hooks failed; Codex or rude windows may not report state" >&2
  fi
  # Its supervisor runs as a service so container agents' questions reach Fulla
  # without anyone opening eg. A daemon started on demand earlier gives way to it.
  cp "$ROOT/box/eg-daemon.service" ~/.config/systemd/user/
  systemctl --user daemon-reload
  systemctl --user enable eg-daemon.service >/dev/null
  pkill -f "$HOME/.local/bin/eg daemon" 2>/dev/null || true
  systemctl --user restart eg-daemon.service
else
  echo "note: go is not installed; eg (the TUI) was not built" >&2
fi
command -v help2man >/dev/null && help2man --no-info --name 'one cloud dev box for agents' \
  --output ~/.local/share/man/man1/egdir.1 egdir || true

# A block of a file that egdir owns, between marker lines; the rest of the file is the user's.
managed_block() { # file source start end
  local file=$1 source=$2 start=$3 end=$4
  touch "$file"
  if grep -qF -- "$start" "$file"; then
    awk -v s="$start" -v e="$end" -v f="$source" '
      $0==s {print; while ((getline l < f) > 0) print l; skip=1; next}
      $0==e {skip=0}
      !skip' "$file" > "$file.new" && mv "$file.new" "$file"
  else
    { echo "$start"; cat "$source"; echo "$end"; } >> "$file"
  fi
}

# Every Claude session on the box reads ~/.claude/CLAUDE.md; keep the egdir section current.
managed_block ~/.claude/CLAUDE.md "$ROOT/AGENTS.md" '<!-- egdir:start -->' '<!-- egdir:end -->'
# Codex reads ~/.codex/AGENTS.md the same way.
mkdir -p ~/.codex
managed_block ~/.codex/AGENTS.md "$ROOT/AGENTS.md" '<!-- egdir:start -->' '<!-- egdir:end -->'

# tmux: a fresh box gets egdir's tmux.conf; a box with its own keeps it, with egdir's settings
# appended as a managed block so later lines win where they overlap.
if [ -e ~/.tmux.conf ] && ! cmp -s "$ROOT/box/tmux.conf" ~/.tmux.conf; then
  managed_block ~/.tmux.conf "$ROOT/box/tmux.conf" '# egdir:start' '# egdir:end'
else
  cp "$ROOT/box/tmux.conf" ~/.tmux.conf
fi
tmux source-file ~/.tmux.conf 2>/dev/null || true

# Claude settings
# First install copies the whole file; afterwards only egdir's hooks are kept current, the rest is yours.
if [ -e ~/.claude/settings.json ]; then
  python3 - "$ROOT/box/claude/settings.json" ~/.claude/settings.json <<'PY'
import json, sys
shipped, path = sys.argv[1:]
ship = json.load(open(shipped))
hooks = ship["hooks"]
try:
    settings = json.load(open(path))
except ValueError:
    sys.exit(f"{path} is not valid JSON; egdir's hooks were not added")
merged = {**settings, "hooks": {**settings.get("hooks", {}), **hooks}}
if "model" in ship:
    merged["model"] = ship["model"]  # the box's agents run the model egdir ships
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

# fulla-host PATH: the shell tool runs egdir, eg, and gh from ~/.local/bin, which a user
# service does not have on PATH. Add the line once; restart only fulla-host when it changes.
unit=~/.config/systemd/user/fulla-host.service
if [ -e "$unit" ] && ! grep -q '^Environment=PATH=' "$unit"; then
  sed -i 's|^\[Service\]$|[Service]\nEnvironment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin|' "$unit"
  systemctl --user daemon-reload
  systemctl --user try-restart fulla-host.service
fi

gh auth status >/dev/null 2>&1 || echo "gh is not logged in: run 'gh auth login' here, then 'egdir apply' to add fulla-host"
echo "egdir $(egdir --version | cut -d' ' -f2) ready. Try: egdir doctor; egdir llms"
