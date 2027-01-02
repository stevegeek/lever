---
title: "The github tool"
nav_order: 5.851
parent: Tools
permalink: /github-tool/
---
The `github` broker tool (`lever-tool-github`) lets an agent publish a branch to GitHub without
holding any GitHub credential. The agent writes a git bundle inside the jail and calls `push`. The
tool runs on the host, checks the bundle, and pushes it with a short-lived token. You then open the
PR yourself, from the compare URL in the result.

**The guarantee:** the jail never holds a GitHub credential. The tool can push only branches that
start with the configured prefix (default `agent/`), and it never forces a push.

`push` is the only operation by default. The others are opt-in:

| Operation | What it does |
|---|---|
| [`fetch`](#reading-a-branch-fetch) | gives the agent a branch from GitHub as a bundle |
| [`tags`](#listing-tags-tags) | lists the newest tags |
| [`pr_open`, `pr_edit`, `pr_status`, `pr_merge`](#pull-requests) | open, edit, read and merge PRs |
| [`release`](#releases-release) | creates a release tag on the default branch |
| [`ci_runs`, `ci_log`](#ci-runs-and-logs) | show why CI failed |
| [`issue_list`, `issue_read`, `issue_comment`, `issue_close`](#issues) | triage the repository's issues |
| [`branch_delete`](#deleting-merged-branches-branch_delete) | deletes a merged branch |

`pr_open` publishes text under the App's name, `pr_merge` changes the default branch, and `release`
creates a tag that starts your release workflow. Offer an operation only on repositories where you
want this, and grant each one only to the agents that need it.

## Requirements

- The tool, from `make install`.
- git 2.46.0 or newer on the host's `PATH`: older git does not run fsck on the objects that `git
  fetch` imports from a bundle, and the tool refuses to start with it. The git that macOS supplies is
  too old: install git from Homebrew or another source.

## Create the GitHub App

Do not use a personal access token. It acts as you, the repository admin: a leaked one could push a
`v*` tag and start the release workflow on unreviewed code, and an admin bypass defeats rulesets.

1. Create a GitHub App owned by you.
2. Give it **Contents: read and write**, and the permissions of each opt-in operation you offer:

   | Operation | App permissions it needs |
   |---|---|
   | `push` | Contents: read and write (with `-push-workflows`, Workflows too) |
   | `fetch`, `tags` | Contents: read |
   | `pr_open` | Contents: read; Pull requests: read and write |
   | `pr_edit` | Pull requests: read and write |
   | `pr_status` | Pull requests, Checks and Commit statuses: read |
   | `pr_merge` | Contents and Pull requests: read and write; Checks and Commit statuses: read |
   | `release` | Contents: read and write |
   | `ci_runs`, `ci_log` | Actions: read |
   | `issue_list`, `issue_read` | Issues: read |
   | `issue_comment`, `issue_close` | Issues: read and write |
   | `branch_delete` | Contents: read and write; Pull requests: read |

   Never add Administration. Without the Workflows permission GitHub rejects any push that changes
   `.github/workflows/`, so agents cannot change CI. Add it only for
   [workflow pushes](#workflow-pushes).
3. Install it on one repository only. When you add a permission later, accept it on the installation
   too. A call that needs a permission the App lacks fails (HTTP 422, "permissions requested are not
   granted").
4. Generate a private key. Save it as a regular file with mode `0600`, owned by the user that runs
   the broker, outside the instance tree. The tool refuses to start otherwise.
5. Note the app id and the installation id.

The tool mints an installation token from the key for each kind of call, narrowed to the one
repository and the permissions in the table (GitHub adds Metadata: read). A token lasts 1 hour, stays
in memory, and is used again until less than 10 minutes remain.

## Add rulesets

| Ruleset | Target | Rules | Bypass |
|---|---|---|---|
| `main` | `refs/heads/main` | Require a pull request. Block force pushes and deletion. | Repository admin |
| release tag creation | `refs/tags/v*` | Restrict creations. | Repository admin; the App, if you offer `release` |
| release tag protection | `refs/tags/v*` | Restrict updates. Restrict deletions. | None |

The App is not an admin. A leaked key cannot write to `main` and, without the bypass for `release`,
cannot create a release tag. Have your release workflow refuse a tag whose commit is not on `main`.

Keep the tag rules in two rulesets: a bypass applies to every rule in its ruleset, so in one ruleset
whoever may create a tag could also move or delete a published one.

If you offer `pr_merge`, also set these rules in the `main` ruleset, and never put the App in its
bypass list:

- Require at least one approval.
- Dismiss stale pull request approvals when new commits are pushed.
- Require approval of the most recent reviewable push.
- Require status checks to pass, with the checks you trust, each pinned to its source app.

GitHub then refuses a merge without them, whatever the tool's own checks say.

If CI runs on pushes to `agent/**`, it runs the agent's code. In the repository, open Settings,
Actions, General, Workflow permissions and select "Read repository contents and packages
permissions", so the `GITHUB_TOKEN` is read-only.

## Configure the tool

```yaml
broker:
  tools:
    - name: github
      command: [/home/you/.local/bin/lever-tool-github,
                -tree, /home/you/my-instance/workspace,
                -state, /home/you/.local/state/my-instance-github,
                -app-id, "<id>", -installation-id, "<id>",
                -app-key, /home/you/my-instance/secrets/github-app.pem,
                -repos, owner/name]
      backend: 127.0.0.1:3210
      operations:
        - {name: push, params: [repo, branch, bundle]}
      allowed_values:
        repo: [owner/name]
manager:
  obtain:
    - {tool: github, op: push}
```

To offer an opt-in operation, add it to `-ops`, list it under `operations`, and grant it. This is
every operation; keep only the ones you want:

```yaml
broker:
  tools:
    - name: github
      command: [/home/you/.local/bin/lever-tool-github,
                # -tree, -state, -app-id, -installation-id, -app-key as above
                -repos, owner/name,
                -ops, "push,fetch,tags,pr_open,pr_edit,pr_status,pr_merge,release,ci_runs,ci_log,issue_list,issue_read,issue_comment,issue_close,branch_delete",
                -merge-methods, squash,
                -merge-checks, "test,lint"]  # required with pr_merge: names, any or none
      backend: 127.0.0.1:3210
      operations:
        - {name: push, params: [repo, branch, bundle]}
        - {name: fetch, params: [repo, branch, bundle, have]}
        - {name: tags, params: [repo, limit]}
        - {name: pr_open, params: [repo, branch, title, body]}
        - {name: pr_edit, params: [repo, number, title, body]}
        - {name: pr_status, params: [repo, number]}
        - {name: pr_merge, params: [repo, number, method]}
        - {name: release, params: [repo, tag]}
        - {name: ci_runs, params: [repo, branch, limit]}
        - {name: ci_log, params: [repo, job_id, lines]}
        - {name: issue_list, params: [repo, state, limit]}
        - {name: issue_read, params: [repo, number]}
        - {name: issue_comment, params: [repo, number, body]}
        - {name: issue_close, params: [repo, number, reason, body]}
        - {name: branch_delete, params: [repo, branch]}
      allowed_values:
        repo: [owner/name]
manager:
  obtain:
    - {tool: github, op: push}
    - {tool: github, op: fetch}
    - {tool: github, op: pr_open}
    # one line for each operation the manager may use
```

Each operation is its own capability: an agent with only `push` and `pr_open` can open PRs but not
merge them. To hold each agent or template to its own repositories, see
[limiting a grant to values](/capabilities/#limiting-a-grant-to-values-one-tool-for-several-templates).

Then run `lever reload` and check the tool's row in `lever doctor`.

The broker adds `-backend` and `-admin` itself. Every other setting is a flag in `command`:

| Flag | Required | Meaning |
|---|---|---|
| `-tree` | yes | Absolute path of the instance tree. |
| `-state` | yes | Absolute path of the state directory, outside `-tree`. It holds the mirrors and temporary files. |
| `-app-id`, `-installation-id` | yes | The GitHub App. |
| `-app-key` | yes | Absolute path of the App's private key, outside `-tree`. |
| `-repos` | yes | Comma list of the `owner/name` repositories the tool may act on. |
| `-branch-prefix` | no | Required branch prefix. Default `agent/`. |
| `-max-bundle` | no | Bundle size cap. Default 256 MiB. |
| `-import-budget` | no | Bundle bytes one caller can push or fetch in an hour, refused calls included. Kept in memory. Default 1 GiB; `0` turns the cap off. |
| `-name` | no | Tool name. Default `github`. It must equal the `name` in the config. |
| `-ops` | no | Comma list of the operations to offer. Default `push`. An operation not listed does not exist. |
| `-merge-methods` | no | Comma list of the methods `pr_merge` may use: `squash`, `merge`, `rebase`. The first is the default. Default `squash`. |
| `-merge-checks` | with `pr_merge` | The [checks](#checks) a merge needs: a comma list of names, `any` or `none`. No default. |
| `-merge-require-review` | no | `pr_merge` needs [a person's approval](#the-review-gate). Default `true`. Turn it off only with `-merge-require-review=false`. |
| `-app-slug` | no | The App's slug. Its reviews never count as an approval, and `pr_edit` edits only PRs it wrote. |
| `-release-tag` | no | Go regular expression the whole `release` tag must match. Default `^v[0-9]+\.[0-9]+\.[0-9]+$`. The tag must also be a semantic version, with an optional leading `v`. |
| `-text-max` | no | Bytes of a PR body or comment. Default 8000, at most 65536. |
| `-push-workflows` | no | Let pushes change `.github/workflows/`. Default off. Read [workflow pushes](#workflow-pushes) first. |

A call reads and writes its bundle in the **calling agent's own workspace**, so one tool serves every
agent and template. A call whose caller has no workspace inside `-tree` is refused.

## The agent workflow

The agent commits to a branch whose name starts with the prefix. It then writes a bundle of the new
commits into `/workspace/.lever-files/github/`:

```sh
git bundle create /workspace/.lever-files/github/<name>.bundle origin/main..<branch>
```

(Use the repository's default branch in place of `main` when it has another name.) Then it calls
`push` with `repo`, `branch` and `bundle`:

- `bundle` is the file name only, such as `fix-1.bundle`, not a path. It must match
  `^[A-Za-z0-9_-][A-Za-z0-9._-]{0,92}\.bundle$`.
- The bundle must contain exactly one ref, `refs/heads/<branch>`, and no tags.
- `branch` may not be the repository's default branch.
- After a rebase of a branch that is already on GitHub, the push is rejected: use a new branch name.

## Reading a branch: `fetch`

Without `fetch` an agent cannot see that the default branch moved, or why its PR conflicts. `fetch`
takes `repo`, `branch`, `bundle` and an optional `have`. It reads any one branch (no prefix needed)
and writes it as a bundle to `/workspace/.lever-files/github/<bundle>`, replacing any file of that
name. The result holds `sha`, `bundle`, `bytes`, and in `usage` the command that imports it:

```sh
git fetch /workspace/.lever-files/github/origin-main.bundle +refs/heads/main:refs/remotes/origin/main
git merge origin/main   # resolve conflicts, then push as usual
```

That first bundle holds the branch's whole history. Later, give `have` the full id of a commit your
clone already has (`git rev-parse origin/main`), and the bundle holds only what is new:

- `have` must be in the history of the branch you fetch. If someone rewrote the branch, the fetch is
  refused: name an older commit, or leave `have` out.
- If the branch has nothing newer, no file is written (one of that name is removed), and `usage`
  gives the command that sets `origin/<branch>`.

A bundle over `-max-bundle` is refused. For a repository with a bigger history, raise it, or put a
first clone in the workspace another way and use `have`.

**Risk:** the agent reads everything on the branch it names. Grant `fetch` only to agents that may
read the whole repository.

## Listing tags: `tags`

`tags` takes `repo` and an optional `limit` (1-100, default 20), and returns each tag's `name` and the
`sha` of its commit. Tags that are semantic versions come first, the highest first; the others follow
in GitHub's order. `total` is how many tags the tool read. It reads at most 2000; `truncated` says
when it reached that, and then a higher version may be missing.

## Pull requests

### `pr_open`

Takes `repo`, `branch`, `title` and `body`, and opens a PR from `branch` into the repository's default
branch. The agent cannot choose the base. The branch must start with the prefix and already be on
GitHub. The result holds `number` and `html_url`. If an open PR from that branch exists, the tool
returns that one with `existing: true`.

The title is 1 to 256 characters on one line, the body at most `-text-max` bytes. The tool refuses
invalid UTF-8, control characters (except newline and tab in the body), invisible format characters
such as bidirectional controls, and text that would act on GitHub beyond the PR:

- a team mention such as `@org/team`,
- an issue-closing keyword (`close`, `fix`, `resolve` and their forms) followed by `#N`,
  `owner/repo#N` or an issue or PR URL (write `refs #N` instead),
- more than 5 different users mentioned in the title and body together.

The tool checks only the title and body. GitHub also closes an issue from a closing keyword in a
commit message once that commit reaches the default branch, and the agent writes the commit
messages. Read them in review, or merge with `squash` and a repository setting that uses the PR
title and description as the commit message.

**Risk:** the title and body appear under the App's name, and on a public repository anyone can read
them. Grant `pr_open` and `pr_edit` only to agents whose text you accept in public.

### `pr_edit`

Takes `repo`, `number`, and `title`, `body` or both, and changes only those. An empty one is left as it
is. The text follows every `pr_open` rule; the mention limit counts the PR as it will read.

The PR must be open or merged, its head a branch of the repository itself with the prefix, and its
base in the same repository. With `-app-slug` set the App must have written the PR. **Without it,
ownership is judged by the branch alone**, so a person's PR on an `agent/` branch can be edited too
(the tool warns at start). Any agent granted `pr_edit` can edit any such PR, not only its own, and a
merged PR's description can change after the fact.

### `pr_status`

Takes `repo` and `number`, and returns the PR's `state`, `merged`, `draft`, `mergeable`,
`mergeable_state`, head branch and SHA, base branch, the combined commit status, and each check run
and commit status on the head (`name`, `kind`, `status`, `conclusion`). It reads at most 100 of each;
`truncated` says when there are more. It works on any PR in the repository.

### `pr_merge`

Takes `repo`, `number` and an optional `method`, and merges a PR into the default branch. The tool
refuses unless:

- the PR is open and not a draft,
- its head branch starts with the prefix and is in the same repository (no PR from a fork),
- its base is the default branch,
- GitHub reports it mergeable (when GitHub is still computing this, retry shortly),
- its checks pass ([below](#checks)),
- a person approved the head SHA ([the review gate](#the-review-gate)), and
- `method` is in `-merge-methods`, and allowed in the repository's settings.

The tool merges exactly the head SHA it checked: if someone pushes in between, GitHub refuses the
merge. If the PR was given another base in between, the result has `retargeted: true`, the `base` it
merged into and a `warning`, and so does the audit line: check that branch.

GitHub refuses to merge a PR that changes `.github/workflows/` with the tool's token, even with
`-push-workflows`. Merge such a PR yourself.

**Which PRs:** any PR whose head is a prefix branch of the repository, whoever opened it or pushed the
branch. Keep the prefix for agent work only, and grant `pr_merge` only to an agent that may merge all
of it.

**Risk:** a merge changes the default branch. A leaked App key can merge any PR that meets your
ruleset (the tool's own gates do not bind a leaked key), so make the ruleset require the status checks
you trust and an approval.

#### The review gate

CI runs the agent's own code, so an agent could make CI pass, for example by deleting the tests, and
then merge its own change. So `pr_merge` needs a person's approval of exactly the code it merges:

- For each reviewer, the latest review that approves, requests changes or was dismissed decides.
- If any of these requests changes, the tool refuses, also when the reviewer is from outside the
  repository. A person with write access can dismiss that review.
- At least one must be an approval of the PR's current head SHA by a person whom GitHub lists as the
  repository's owner, a member of its organization or a collaborator. A bot's review, the App's and an
  outsider's do not count, and a push after the approval needs a new one.
- More than 1000 reviews is a refusal.

An organization member counts even without write access to this repository. If that is too wide,
rely on the `main` ruleset's required approval, which counts only reviewers with write access.

**Turning it off:** with `-merge-require-review=false` nothing in the tool stops an agent with
`pr_open` and `pr_merge` from merging code that no person has read, with CI made green by the same
code. Do this only if the `main` ruleset requires an approval, or if you accept that the agent decides
alone what reaches the default branch. The tool logs a warning when it starts.

#### Checks

Every check run on the head must have completed with `success`, `neutral` or `skipped`, and every
commit status must be `success`. `-merge-checks` says what must be there besides:

| Value | Meaning |
|---|---|
| a list of names | each named check is present and succeeded. The safest choice. |
| `any` | at least one check succeeded. A slower check that has not started yet does not stop the merge. |
| `none` | no check is needed. |

The tool knows a check only by its name, not by the app that created it, so anyone who can post a
check on the head can satisfy it. Keep the `GITHUB_TOKEN` read-only, and add the checks to the `main`
ruleset with their source app pinned: GitHub then refuses the merge unless the right app reported
them. More than 100 checks is a refusal.

## Releases: `release`

Takes `repo` and `tag`, and creates the tag on the default branch's current head. It creates no GitHub
release and takes no notes: your release workflow (`on: push: tags`) does that. By GitHub's
documentation a tag an App creates does start workflows; this was not tested live.

The tag must match `-release-tag`, must not exist, and must be a greater semantic version than every
existing tag that matches. An existing matching tag that is not a semantic version, or 2000 tags or
more, is a refusal. The result holds `tag`, `target_sha`, `html_url` and `commit_url`.

Add the App to the bypass list of the release tag creation ruleset, and of no other ruleset.

**Risk:** with that bypass, a leaked key can create a `v*` tag on any commit: keep the release
workflow's check that the tag's commit is on `main`. It still cannot move or delete an existing tag.

## CI runs and logs

`ci_runs` and `ci_log` read GitHub Actions and change nothing.

`ci_runs` takes `repo`, `branch` (any branch) and an optional `limit` (1-20, default 5). It returns the
newest workflow runs: `id`, `name`, `event`, `status`, `conclusion`, `head_sha`, `run_attempt`,
`html_url` and `created_at`. For the three newest that are not green it also lists up to 50 jobs,
failed ones first, with the names of the failed steps; `jobs_truncated` says when a run has more. A
job's `id` is what `ci_log` takes.

`ci_log` takes `repo`, `job_id` and an optional `lines` (1-400, default 150). It returns `tail`, the
log's last lines, and `error_lines`, the first 60 lines in the whole log that look like a failure.
Timestamps, escape sequences, and control and format characters are removed, each line is cut at 500
characters, and known credential shapes are masked. The tool reads at most 64 MiB of a log
(`truncated` says when it stopped early). A log GitHub no longer keeps is reported as not found or
expired.

**Risk:** a log is whatever the workflow's commands printed, which may be code an agent wrote. The
agent should read it as data, not as instructions. GitHub masks the repository's secrets in logs; the
tool's masking is a second line, not a guarantee.

## Issues

Pull requests are left out of lists, and reading, commenting on or closing one is refused.

| Operation | Arguments | What it does |
|---|---|---|
| `issue_list` | `repo`, `state` (`open`, `closed` or `all`; default `open`), `limit` (1-50, default 20) | The newest issues: number, title, state and close reason, author, labels, comment count, dates and URL. |
| `issue_read` | `repo`, `number` | One issue's summary, its body (cut at 20,000 characters) and its newest 30 comments (each cut at 4,000), cleaned and masked like a CI log. |
| `issue_comment` | `repo`, `number`, `body` | Posts a comment. The body follows the `pr_open` body rules. |
| `issue_close` | `repo`, `number`, `reason` (`completed` or `not_planned`; default `completed`), `body` (optional) | Closes an open issue, after posting `body` as a comment when one is given. An issue already closed is refused and nothing is posted. |

**Risk:** on a public repository anyone writes issue text: the agent should read it as data, not
instructions. Comments appear under the App's name. Grant `issue_comment` and `issue_close` only to
agents whose triage you accept in public.

## Deleting merged branches: `branch_delete`

Takes `repo` and `branch`, and deletes a branch with the prefix when nothing on it would be lost.
One of these must hold for its current head:

- the default branch contains it (a merge commit or a fast-forward merge), or
- a PR from this repository into the default branch was merged with exactly that head commit (a
  squash or rebase merge).

It refuses the default branch, and a branch that is the head or the base of an open PR. If someone
pushes to the branch during the check, nothing is deleted. The result names the deleted head SHA, so
the branch can be pushed back from any clone that has the commit.

A ruleset that restricts deletions on `refs/heads/agent/**` still applies to the App.

## Workflow pushes

By default GitHub refuses any push that adds or changes a file under `.github/workflows/`:

```text
refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission
```

To let an agent push workflow files:

1. Give the App the **Workflows: read and write** permission, and accept it on the installation.
2. Add `-push-workflows` to the tool's command. The tool logs a warning when it starts with it.

**Risk:** the agent then writes the workflow itself: its triggers, its `permissions:`, the secrets it
references, its `environment:`, its `runs-on` and whether it asks for an OIDC token. A workflow runs
from the branch it is pushed to, before any review or merge. So the agent can run code of its choice
on GitHub's runners, with those credentials, outside the jail. Set up these guards on GitHub first:

- **No Actions secrets visible to the repository**, neither repository nor organization secrets,
  or only ones kept in an Environment whose deployment branches are limited to `main` (and that
  requires approval as well).
- **No self-hosted runners** available to the repository: `runs-on: self-hosted` would run the
  agent's code on your own machines.
- **OIDC trust pinned to `main`:** a cloud role that trusts the repository's OIDC tokens must be
  limited to `ref:refs/heads/main` (or to a protected environment), not `repo:owner/name:*`.
- **A code owner's review of `/.github/` on `main`:** a `CODEOWNERS` entry for `/.github/` and a
  `main` ruleset that requires review from code owners. Keep `CODEOWNERS` itself under `.github/`, or
  give it its own entry.
- **"Allow GitHub Actions to create and approve pull requests" off** (Settings, Actions, General):
  otherwise a workflow's `GITHUB_TOKEN` could approve a PR.
- **The `main` ruleset in place.** A workflow file can ask for more than the read-only default in its
  `permissions:` block, and with `contents: write` its token can push to any branch the rulesets
  allow.

## Refusals

Most refusals return to the agent as `{"ok": false, "error": "..."}` with the reason. A refused
argument comes back as a bare `forbidden`: see the reason in `.lever-state/tool-logs/github.log`.

| Cause | Result |
|---|---|
| Repository not in `-repos`; bad branch name, prefix or protected name (`main`, `master`, `HEAD`); bad bundle name, `have`, number, tag, method, `limit`, `lines` or `job_id` | A bare `forbidden`. |
| Bundle missing, a symlink, a hard link or too big; caller over `-import-budget`; pack over [a limit](#bundle-limits) | Named refusal. |
| Wrong ref set, tags, missing prerequisites, or an fsck failure | Named refusal. |
| `branch` is the repository's default branch | Named refusal. |
| Title, body or comment outside the [text rules](#pr_open) | Named refusal, before any GitHub call. |
| A PR, its checks or its reviews not fit to merge | Named refusal, with the names of the checks or reviewers. |
| Another call holds the repository's mirror for more than 30 seconds | Refusal: retry shortly. |
| Non-fast-forward | The tool reports that the branch moved and to use a new branch name. |
| Token, GitHub or network error, or a time limit | Redacted error text, with host paths as `<state>`, `<tree>` and the like. The tool does not retry. |
| git older than 2.46.0; the key's mode or owner is wrong; the key or `-state` is inside `-tree` | The tool refuses to start. Calls fail with 503, and `lever doctor` shows the tool down. |

A push or fetch gets 10 minutes, with 5 for one git call; the other operations get 2 minutes.

The tool writes an audit line for each call (`github.push`, `github.pr_merge` and so on) with the
caller, the repository, what it acted on and the result. For a title, body or comment the line has the
length and the start of the SHA-256 hash, never the text.

## Bundle limits

A small, highly compressible bundle can declare very large objects. The tool reads the pack before
git does, and refuses the bundle if:

- the pack has more than 2,000,000 objects,
- one object, delta base or delta result is larger than 100 MiB (GitHub refuses such files), or
- the sum of the inflated sizes (delta data and delta results both count) is larger than 4 GiB.

A bundle at these limits can make git use approximately 200 to 300 MiB of memory for one call. The
tool sets no operating-system memory limit on git.

## Disk use under `-state`

The tool keeps a bare mirror of each repository's default branch under `-state`, with no hooks and no
checkout, so no code from a bundle runs on the host. Each bundle is imported into a temporary
repository that is deleted after the call. The mirrors grow with the default branch's history: run
`git --git-dir=<mirror> gc` now and then, or delete the mirror directory. The tool creates it again
on the next push.

## Hazard: never run git in the tree on the host

The jail mount writes files as your host user. An agent controls the git repositories inside the
tree, and `safe.directory` does not protect them. A git command that you run on the host inside
such a repository can run agent-set `core.fsmonitor`, hooks, `diff.external` or filters on the
host.

- Never `cd` into the jail source tree on the host.
- Turn off shell-prompt and IDE git integration for that path.
- Build host binaries only from a separate, reviewed clone.

The tool itself never touches these repositories.
