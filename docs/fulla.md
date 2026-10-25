# Fulla and egdir

Fulla is the only thing outside the box that knows about it. Two pieces.

## Webhook (in the fulla repo)

`POST /egdir/hook`, bearer `EGDIR_NOTIFY_SECRET` (a Fly secret on `fulla`). Body from `box/egdir-notify`:

```json
{"host":"egdir","window":"norns","event":"Notification","session_id":"…","cwd":"/home/anson/projects/norns","message":"Claude needs your permission to…","title":null}
```

`event` is `Notification` or `Stop`. Forward to Telegram as one line: window, event, message. Keep the last event per window in Fulla's store so `egdir_status` can say what each window last did.

## Tools (a Norns worker on the box)

A worker on the box connects outbound to Norns on Fulla's tenant and registers four tools. Nothing inbound reaches the box, no ssh key leaves the laptop, and Fulla calls them like every other tool. The worker is a systemd user service beside the tmux one, Python SDK, about sixty lines.

| tool | runs |
|---|---|
| `egdir_status()` | `tmux list-windows -t main -F '#W #{window_activity} #{window_bell_flag}'`, joined with the last hook event per window |
| `egdir_tail(window, lines=40)` | `tmux capture-pane -p -t main:<window> -S -<lines>` |
| `egdir_send(window, text)` | `tmux send-keys -t main:<window> -l <text>` then `Enter` |
| `egdir_new(name, git_url?, prompt?)` | `egdir-new <name> [git-url]`, then `egdir_send` the prompt if given |

`egdir_send` is the fallback for answering a question when Claude Code remote control is not available. Try remote control first.

Power on and off stays out of Fulla for now. A Hetzner token on her app is a bigger secret than the feature is worth; stop the box by hand when you want to.

## What this gives

A Fulla trigger can open a window at 3am and hand Claude a task. A Claude question that needs you while you are away becomes a Telegram message, and if it needs a decision Fulla can park on `ask_human` until you answer. Her morning brief can say what every window did overnight.
