---
title: Conventions
nav_order: 8
---
# Conventions (recommended, not enforced)

`lever` requires little of your tree: it must be a subdirectory of the instance root and not itself a git
repository, and each worker needs a directory in it. These patterns are only recommendations.

## One directory per worker

Keep each worker's directory at `workers/<name>/`, a plain directory. Put its git repositories *inside*
it: one worker can then hold one repository or several. Keep what the workers must not see, such as your
knowledge base and tools, elsewhere in the tree: only the manager sees the whole tree.

## Track tasks yourself

Lever keeps no task records and no link between a task and an agent. When the manager dispatches work,
have it record a task in your instance, and have the worker repeat the task's id in its messages. The
events tell you *how it is going*; your records say *what* was asked and *whether it is done*. See
[the dispatch loop](/architecture/#4-the-dispatch--notification-loop).
