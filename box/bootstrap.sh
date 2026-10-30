#!/usr/bin/env bash
# First contact, run over ssh as the user: packages, no sleeping, gh auth, clone egdir, hand off to the installer.
set -euo pipefail
source ~/.config/egdir/env
export PATH="$HOME/.local/bin:$PATH"

# Packages the box needs, installed when sudo works without a password prompt; otherwise say so.
if command -v pacman >/dev/null; then
  want=(tmux mosh git github-cli curl jq help2man ripgrep fd base-devel unzip)
  missing=(); for p in "${want[@]}"; do pacman -Qi "$p" >/dev/null 2>&1 || missing+=("$p"); done
  install_cmd=(sudo pacman -S --needed --noconfirm)
  hint="sudo pacman -S --needed"
else
  want=(tmux mosh git gh curl jq help2man ripgrep fd-find build-essential unzip)
  missing=(); for p in "${want[@]}"; do dpkg -s "$p" >/dev/null 2>&1 || missing+=("$p"); done
  install_cmd=(sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq)
  hint="sudo apt install"
fi
if [ ${#missing[@]} -gt 0 ]; then
  if sudo -n true 2>/dev/null; then
    command -v apt-get >/dev/null && sudo apt-get update -qq
    "${install_cmd[@]}" "${missing[@]}"
  else
    # The installer fetches gh itself and egdir needs none of the rest to run; say what is missing and go on.
    echo "note: sudo needs a password here, so these were not installed:  $hint ${missing[*]}"
  fi
fi
command -v docker >/dev/null || echo "note: docker is not installed; projects that use compose will want it (https://get.docker.com)"

# A box that hosts agents does not sleep.
if sudo -n true 2>/dev/null; then
  sudo systemctl mask sleep.target suspend.target hibernate.target hybrid-sleep.target >/dev/null 2>&1 || true
  sudo loginctl enable-linger "$USER" || true
fi

# gh: a token when given, else whatever login the box already has. Without either, the
# checkout egdir-setup copied over is used as is and `gh auth login` is a first-session job.
if ! gh auth status >/dev/null 2>&1 && [ -n "${GH_TOKEN:-}" ]; then echo "$GH_TOKEN" | gh auth login --with-token; fi
gh auth status >/dev/null 2>&1 && gh auth setup-git
if [ -d ~/.egdir/.git ]; then
  git -C ~/.egdir pull --ff-only || true   # over whatever remote the clone has, ssh key or gh
elif gh auth status >/dev/null 2>&1; then
  gh repo clone nornscode/egdir ~/.egdir
fi
[ -f ~/.egdir/box/install.sh ] || { echo "no ~/.egdir checkout and gh is not logged in; run bin/egdir-setup from the laptop"; exit 1; }
exec bash ~/.egdir/box/install.sh
