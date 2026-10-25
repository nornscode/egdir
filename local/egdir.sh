# source this from ~/.zshrc
EGDIR_HOST=${EGDIR_HOST:-egdir}
EGDIR_USER=${EGDIR_USER:-anson}

# Attach to the box's tmux (creating it if needed). mosh survives sleep and roaming.
egdir() {
  if command -v mosh >/dev/null; then
    mosh "$EGDIR_USER@$EGDIR_HOST" -- tmux -u new -A -s main "$@"
  else
    ssh -t "$EGDIR_USER@$EGDIR_HOST" tmux -u new -A -s main "$@"
  fi
}
egdir-ssh() { ssh "$EGDIR_USER@$EGDIR_HOST" "$@"; }
# Forward a port from the box: egdir-port 3000 [local]
egdir-port() { ssh -N -L "${2:-$1}:localhost:$1" "$EGDIR_USER@$EGDIR_HOST"; }

# Laptop tmux: add to ~/.tmux.conf so prefix-g opens the box in a window.
#   bind-key g new-window -n egdir "mosh anson@egdir -- tmux -u new -A -s main"
