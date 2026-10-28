#!/usr/bin/env bash
# First contact, run over ssh as the user: packages, no sleeping, gh auth, clone egdir, hand off to the installer.
set -euo pipefail
source ~/.config/egdir/env
: "${GH_TOKEN:?GH_TOKEN missing from ~/.config/egdir/env}"
export PATH="$HOME/.local/bin:$PATH"

# Packages the box needs, installed when sudo is available without a password prompt; otherwise say so.
want=(tmux mosh git gh curl jq help2man ripgrep fd-find build-essential unzip)
missing=(); for p in "${want[@]}"; do dpkg -s "$p" >/dev/null 2>&1 || missing+=("$p"); done
if [ ${#missing[@]} -gt 0 ]; then
  if sudo -n true 2>/dev/null; then
    sudo apt-get update -qq && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "${missing[@]}"
  else
    echo "install these first:  sudo apt install ${missing[*]}"; exit 1
  fi
fi
command -v docker >/dev/null || echo "note: docker is not installed; projects that use compose will want it (https://get.docker.com)"

# A box that hosts agents does not sleep.
if sudo -n true 2>/dev/null; then
  sudo systemctl mask sleep.target suspend.target hibernate.target hybrid-sleep.target >/dev/null 2>&1 || true
  sudo loginctl enable-linger "$USER" || true
fi

gh auth status >/dev/null 2>&1 || echo "$GH_TOKEN" | gh auth login --with-token
gh auth setup-git
if [ -d ~/.egdir/.git ]; then git -C ~/.egdir pull --ff-only; else gh repo clone nornscode/egdir ~/.egdir; fi
exec bash ~/.egdir/box/install.sh
