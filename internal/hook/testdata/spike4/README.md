# Spike 4 payloads

Recorded 2026-12-07 from codex-cli 0.174.0 with a scratch `CODEX_HOME`
and a stub model; see "Spike 4" in docs/best-in-breed.md. Paths are
rewritten and nothing else in a kept record is.

- `hooks.jsonl`: every hook payload in order, a `{"case": …}` line
  before each case (plain, tool, approve, question, sub, subask, hang,
  fail529, fail401, subfail, quit).
- `session-<id>.jsonl`: Codex's session files cut down to the records
  eg reads: the first line, each turn's start and end, and the notes
  Codex appends for a finished child and an interrupted turn. `…0db1`
  is the parent; the other three are its children (finished, declined,
  failed).
