# Fulla and egdir

Fulla is the only thing outside the box that knows about it. Two pieces, both in the fulla repo.

## Webhook

`POST /egdir/hook`, bearer `EGDIR_NOTIFY_SECRET` (a Fly secret on `fulla`). Body from `box/egdir-notify`:

```json
{"host":"egdir","window":"norns","event":"Notification","session_id":"…","cwd":"/home/anson/projects/norns","message":"Claude needs your permission to…","title":null}
```

`event` is `Notification` or `Stop`. Forward to Telegram as one line: window, event, message. Keep the last event per window in Fulla's store so `status` can answer without ssh.

## Tools

All shell over `ssh anson@egdir` from fulla-serve (Fulla's Fly app joins the tailnet with its own auth key, or uses a Tailscale ACL tag). Fly secret `EGDIR_SSH_KEY`.

| tool | command |
|---|---|
| `egdir_status` | `tmux list-windows -t main -F '#W #{window_activity} #{window_bell_flag}'` |
| `egdir_tail(window, lines=40)` | `tmux capture-pane -p -t main:<window> -S -<lines>` |
| `egdir_send(window, text)` | `tmux send-keys -t main:<window> -l <text>` then `Enter` |
| `egdir_new(name, git_url?)` | `egdir-new <name> [git-url]` |
| `egdir_power(on|off)` | Hetzner API `POST /servers/{id}/actions/poweron` / `poweroff`; needs `HCLOUD_TOKEN` |

`egdir_send` is the fallback for answering a question when Claude Code remote control is not available. Try remote control first.
