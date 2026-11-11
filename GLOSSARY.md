# Glossary

The words egdir uses, and what each one means. One word per thing. When a
term here conflicts with how code or a doc speaks, the doc or code is
wrong.

## Host

A machine: this laptop, the box, a cloud box. A host runs workspaces. It
is reached over ssh, or it is the machine you are on. Formerly
"environment" (renamed 2026-10-31).

## Workspace

A place on a host where work happens: a stack of repositories side by
side, and what the stack needs to run. A workspace is created rarely,
takes a while to make, and stays up. On a plain host it is a folder; on
a box with Docker it may be a container. A workspace is never itself a
repository; the repositories sit inside it. It is running when its
session is open and stopped when it is not, and it is remembered either
way until a person removes it. Threads live inside a workspace.

## Thread

One piece of work inside a workspace: a branch across the repositories it
touches, its agents, and the windows that work opened. A thread is cheap
and opens in seconds, and may open with no agent yet. It is the unit a
person thinks in, the unit the screen lists, and the unit that needs
attention. Every agent works in a thread; a thread usually has one and
may have several. A thread remembers its agents' conversations, so it
can be resumed after its windows are gone.

## Repository

One git checkout inside a workspace. A thread holds a worktree of each
repository it touches. A recipe calls it a component.
"Project" is not a term; where older text says project it means a
repository.

## Agent

A coding agent process (Claude Code, Codex) running in a window inside
a thread, named for what it is: its window is `<thread>/<profile>`
(`desk-K/claude`, `desk-K/claude-2`, `desk-K/codex`) and the row under
the thread reads `claude`, `claude 2`, `codex`. The thread's shell is
`<thread>/shell`.
It reports its own state through hooks: working, waiting, idle, done,
failed.

## Window

A tmux window inside a workspace's session. It runs an agent, a shell,
or a service. A window belongs to the thread whose directory holds it.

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

A route that carries a service's port to another machine.
