# The workspace contains the thread, not the other way round

A thread often touches several repositories, which made it look like the
outer object with the workspace as a detail of it. We decided the other
way, 2026-10-31: a workspace is a folder holding a stack of repositories
and what they need to run, and a thread is a branch across those
repositories with an agent, inside one workspace. The slow, expensive
things (clones, containers, databases, tunnels) live in the workspace so
that a thread opens in the time a worktree takes; a thread that defined
its own environment could not be cheap. A change that spans two stacks is
a thread of the same name in each workspace, joined by nothing but the
name, until some real piece of work needs more.

Considered: thread above workspace (rejected: every thread would pay for
its environment); a cross-workspace thread object (deferred: nothing has
needed it).
