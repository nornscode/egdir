# Spike 1 and 2 payloads

Claude Code's own hook payloads and transcript entries, the fixtures for
slice B of docs/best-in-breed.md. Recorded 2026-12-09 from Claude Code
2.1.340, each case one interactive session in a scratch directory with
logging hooks and `--setting-sources project`. Paths are rewritten and
nothing else in a kept record is.

- `hooks.jsonl`: every hook payload in order, a `{"case": …}` line before
  each case:
  - `sub`: one background subagent that sleeps and hands back. `Stop`
    fires with it in `background_tasks`; the hand-back `UserPromptSubmit`
    comes before its `SubagentStop` here (spike 1, on 2.1.337, saw the
    other order), and that `SubagentStop` still lists the child itself as
    running.
  - `subask`: the same in `--permission-mode default`, so the child's
    `Bash` call asks. Its `PermissionRequest` carries `agent_id` and
    `agent_type`; the `Notification` (`permission_prompt`) for the same
    prompt carries neither.
  - `shell`: one background shell. `Stop` lists it with `type: "shell"`;
    its end wakes the agent with a `UserPromptSubmit`.
  - `fail400`: `ANTHROPIC_BASE_URL` at a local stub answering 400. No
    retries; `StopFailure` fires at once with `error: "unknown"`.
  Each case ends with a `SubagentStop` whose `agent_type` is `""`: the
  prompt-suggestion helper, which the hook ignores.
- `transcript-fail400.jsonl`: that session's file cut to its two
  conversation lines and the fields eg reads; the second is the
  `isApiErrorMessage` entry.
- `transcript-fail529.jsonl`: the same from spike 2's own session
  (2026-12-07, Claude Code 2.1.337, a stub answering 529). Its
  `StopFailure` payload was not kept; the test writes one as the doc
  describes it.
