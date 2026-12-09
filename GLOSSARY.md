# Glossary

The words egdir uses, and what each one means. One word per thing. When a
term here conflicts with how code or a doc speaks, the doc or code is
wrong.

## Host

A machine: this laptop, the box, a cloud box. A host holds placements of
workspaces. It is reached over ssh, or it is the machine you are on.
Formerly "environment" (renamed 2026-10-31; not "environment" again).

## Workspace

A stack of repositories that are worked on together, and what the stack
needs to run. A workspace is declared once, in the atlas, and does not
belong to a host: it is placed on one or more hosts. It is never itself a
repository; the repositories sit inside it. Threads live inside a
workspace's placement.

## Placement

A workspace realised on one host: a folder holding its repositories side
by side, and a session of the workspace's name. A placement is running
when its session is open and stopped when it is not. The same workspace
may be placed on several hosts.

## Atlas

The declared half of egdir: what should exist. Hosts, repositories,
workspaces, agent profiles, and credentials by name. It is a git
repository the person owns, the same on every host, written by hand or by
eg. What is running is observed, on each host, and is not in the atlas.

## Thread

One piece of work inside a workspace: a branch across the repositories it
touches, its agents, and the terminals that work opened. A thread is cheap
and opens in seconds, and may open with no agent yet. It is the unit a
person thinks in, the unit the screen lists, and the unit that needs
attention. Every agent works in a thread; a thread usually has one and
may have several. A thread remembers its agents' conversations, so it
can be resumed after its terminals are gone.

A thread you are done with is **settled**: its terminals and services
stop, its worktrees and branch stay to review and push, and running an
agent in it again wakes it. One you are done looking at is **archived**:
its worktrees go too, the branch stays, and the lists leave it out.
Settled is a decision, not a state an agent reaches; an agent that
stopped leaves its thread idle. Archiving was called closing.

## Repository

A git repository, declared once in the atlas by its URL and default
branch, and checked out in the placement of every workspace that holds
it. A thread holds a worktree of each repository it touches. A recipe
calls a repository a component. "Project" is not a term.

## Agent

A terminal whose process is a coding agent (Claude Code, Codex, pi, amp),
inside a thread, named for what it is: `claude`, `codex`, a second
`claude 2`. It runs from a profile, which says the agent's kind and its
models. It reports its own state through hooks: working, waiting, idle,
done, failed.

## Subagent

A helper an agent starts inside its own process (Claude Code's `Agent`,
Codex's `spawn_agent`). It has no terminal of its own: eg shows it as a
read-only child of its agent, and an agent with a subagent still running
is working. A thread an agent asks eg to open is a thread, not a
subagent.

## Session

An agent's conversation. It belongs to a thread and can be resumed after
the agent's terminal is gone. Observed, never declared.

## Credential

A key or a login an agent or a service uses. Declared in the atlas by
name only; each host keeps its value, never git.

## Terminal

A pty in a workspace's placement, of one of three kinds: an agent, a
shell, or a service. A terminal belongs to the thread whose directory
holds it. Formerly "window" (renamed 2026-11-11).

## Attention

Why a thread needs a person: it is waiting on an answer, it failed, or
it finished a turn nobody has looked at yet.

## Ask

What a waiting agent wants from a person: permission to run a tool, or an
answer to a question.

## Recipe

A workspace's description of its stack: which components it holds, how
each is set up and run, and which databases they share. One recipe makes
the same stack as a folder on a laptop or as a container on a box. A
repository with no run command is a component and nothing more.

## Component

One entry in a recipe: a repository, and, when the recipe gives it a run
command, the service that repository provides.

## Service

A component that runs and listens: an app server, a worker, a database.
A workspace's services are **borrowed** by its threads by default. A
thread that runs its own copy of a service, on its own port with its own
cloned database, **owns** it.

## Template

The known state of a workspace's database, taken after setup, that a
thread's owned database is cloned from. Refreshing it is a deliberate
act, a snapshot.

## Tunnel

A route that carries a service's port to another machine. It exists while
some client holds it open, and is never declared.
