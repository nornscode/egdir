#!/usr/bin/env bash
# First contact, run over ssh as the user: authenticate gh, clone egdir, hand off to the installer.
set -euo pipefail
source ~/.config/egdir/env
: "${GH_TOKEN:?GH_TOKEN missing from ~/.config/egdir/env}"
export PATH="$HOME/.local/bin:$PATH"
gh auth status >/dev/null 2>&1 || echo "$GH_TOKEN" | gh auth login --with-token
gh auth setup-git
if [ -d ~/.egdir/.git ]; then git -C ~/.egdir pull --ff-only; else gh repo clone nornscode/egdir ~/.egdir; fi
exec bash ~/.egdir/box/install.sh
