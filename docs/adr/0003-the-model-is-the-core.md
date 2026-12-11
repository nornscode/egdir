# The model of work surfaces is the core, declared in a git atlas

egdir grew as a TUI over tmux, and its knowledge was scattered: hosts in a
hand-edited config, workspaces and threads in each host's own database,
services in a per-folder recipe, tunnels in the TUI's memory, credentials
in an env file. Nothing synced between hosts, and every client kept some
state of its own. We decided, 2026-11-11, that the model of the person's
work surfaces is the product, and every interface is a window into it.

The model has two halves. **Declared** state is what should exist: hosts,
repositories, workspaces and where they are placed, agent profiles, and
credentials by name. It lives in the **atlas**, a git repository the
person owns, cloned on every host and written both by hand and by eg's
verbs. Git is the sync, the history, and the review. **Observed** state is
what is running: placements, threads, terminals, services, tunnels,
sessions. Each host's supervisor observes its own and is not replicated;
clients combine the hosts they reach. A workspace is declared once and
placed on hosts, which is what lets a thread move between them. The
supervisor serves both halves through one API, and the TUI, CLI, other agents,
and hooks are clients of it.

Considered: a database or service of our own for sync (rejected: a server
to run, and no history or review for free); each host's config as truth
with sync between them (rejected: no single place to read or edit the
model); threads declared in the atlas (rejected: they are cheap and
short-lived, and their branch already syncs through git).
