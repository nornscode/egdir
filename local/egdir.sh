# source this from ~/.zshrc
EGDIR_HOST=${EGDIR_HOST:-egdir}   # ~/.ssh/config Host, written by bin/egdir-create

# Attach to the box's tmux (creating it if needed). mosh survives sleep and roaming.
egdir() {
  if command -v mosh >/dev/null; then
    mosh "$EGDIR_HOST" -- tmux -u new -A -s main "$@"
  else
    ssh -t "$EGDIR_HOST" tmux -u new -A -s main "$@"
  fi
}
egdir-ssh() { ssh "$EGDIR_HOST" "$@"; }
# Forward a port from the box: egdir-port 3000 [local]
egdir-port() { ssh -N -L "${2:-$1}:localhost:$1" "$EGDIR_HOST"; }

# Laptop tmux: add to ~/.tmux.conf so prefix-g opens the box in a window.
#   bind-key g new-window -n egdir "mosh egdir -- tmux -u new -A -s main"
# Laptop tmux: prefix-e opens the workspace picker in a popup (bin/egdir-ui).
#   bind e display-popup -E -w 90% -h 85% -e EGDIR_HOST=user@host "/path/to/egdir/bin/egdir-ui"
#   bind C-p display-popup -E -w 70% -h 60% -e EGDIR_HOST=user@host "/path/to/egdir/bin/egdir-ui --palette"
