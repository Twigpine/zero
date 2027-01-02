# Zero Specialists

Specialists are named sub-agents that Zero can delegate focused work to through
the `Task` tool. A specialist is a markdown manifest with YAML-style
frontmatter plus a system prompt body.

Specialists can be built in, user-scoped, or project-scoped:

| Scope | Path | Notes |
| --- | --- | --- |
| Built-in | compiled into Zero | `worker`, `explorer`, and `code-review` ship with the binary. |
| User | `~/.config/zero/specialists/*.md` | Available across local workspaces. |
| Project | `.zero/specialists/*.md` | Shared with the current repository when committed. |

Zero loads project specialists for delegation only after you run `zero trust`
in the workspace. Review them first with `zero specialist list` and
`zero specialist show <name>`. These commands inspect project files even
before trust. You can revoke trust with `zero trust remove`.

When names match, user specialists take precedence over trusted project
specialists, which take precedence over built-ins. The delegation prompt and
Task approval requests identify specialists that use project instructions,
including through `extends`.

A user specialist that extends a project specialist needs that project to be
trusted. Until then Zero leaves it out, says so when the run starts, and keeps
your other specialists available.

## CLI Management

```bash
zero specialist list
zero specialist show worker
zero specialist path

zero specialist create api-review \
  --project \
  --description "Reviews API changes" \
  --tools read-only,plan \
  --prompt "Review API changes for compatibility and missing tests."

zero specialist edit api-review --project
zero specialist delete api-review --project
```

Use `--json` with `list`, `show`, `path`, `create`, or `delete` when scripting.
`create --force` replaces an existing manifest, but refuses symlink overwrites.
`edit` also refuses symlink manifests before opening `$VISUAL` or `$EDITOR`.

## Manifest Format

```markdown
---
name: api-review
description: Reviews API changes for compatibility and missing tests.
tools:
  - read-only
  - plan
---

Review API changes for behavior regressions, compatibility breaks, and missing
tests. Report concrete findings with file paths.
```

Supported frontmatter keys:

| Key | Purpose |
| --- | --- |
| `name` | Lowercase specialist id. Use letters, numbers, and dashes. |
| `description` | Short summary shown in listings and task metadata. |
| `extends` | Optional base specialist to inherit prompt/model/tools from. |
| `model` | Optional model override. Empty means inherit the parent model. |
| `reasoningEffort` | Optional reasoning effort override. |
| `tools` | Array of tool categories or tool ids. |

If the body is empty and `description` is set, Zero uses the description as the
system prompt and reports a warning in `zero specialist show`.

## Tool Selection

Known categories:

| Category | Tools |
| --- | --- |
| `read-only` | `read_file`, `list_directory`, `grep`, `glob` |
| `edit` | read-only tools plus `write_file`, `edit_file`, `apply_patch` |
| `execute` | read-only tools plus `bash` |
| `plan` | `update_plan` |

Specialist manifests cannot enable `Task`, `TaskOutput`, `TaskStop`, or
`GenerateSpecialist`, so child specialists cannot spawn more specialists or
author new ones.

## Agent Tools

Zero registers these tools for top-level agent runs:

| Tool | Purpose |
| --- | --- |
| `Task` | Launch a specialist sub-agent for a focused prompt. |
| `TaskOutput` | Read or block on a background specialist task's output. |
| `TaskStop` | Stop a running background specialist task. |
| `GenerateSpecialist` | Create a project-local specialist manifest from a description. |

`GenerateSpecialist` is project-scoped only. It writes to
`.zero/specialists`, not the user specialist directory.

Example LLM-facing `Task` payload:

```json
{
  "name": "explorer",
  "description": "Find session storage code",
  "prompt": "Find the files that create, load, and list sessions."
}
```

Background task payload:

```json
{
  "name": "worker",
  "description": "Audit release docs",
  "prompt": "Check the release docs for stale TypeScript references.",
  "run_in_background": true
}
```

The returned `task_id` is also the child session id. Use it with
`TaskOutput`, `TaskStop`, or `Task` resume.

## Running a Plan

The `zeromaxing` profile adds the `orchestrate` tool, which runs several
specialists as one plan. Turn it on with `/profile zeromaxing`, or
`zero exec --exec-profile zeromaxing "..."`. It also raises the turn budget and
reasoning effort and turns on self-correction, so it costs more than the other
profiles.

A plan is a list of up to 32 tasks. Each has an `id`, a `prompt`, an `agent`
(`explorer` when omitted) and an optional `depends_on` list. The report of a
task is passed to the tasks that depend on it.

- Read-only specialists run in parallel, 4 at a time by default and at most 8
  (`max_parallel`).
- Specialists that can edit or run commands run alone, in your workspace.
- `max_tokens` is one budget for the whole plan. Once it is spent, running tasks
  finish and no new one starts.
- `effort` and `model` set the reasoning effort and the model of one task. They
  accept what a specialist file accepts.
- `retries` lets a read-only task run up to 3 more times after a failure. A task
  that can make changes is not repeated.
- When the provider refuses a task because of its login or because the quota is
  used up, running tasks finish and no new task or attempt starts.
- A plan reads the specialist files once, when it starts.
- When a task fails, the tasks that depend on it are skipped and the others go
  on. A plan that did not complete every task is reported as an error.
- The result names the tools each completed task used, so a review that read
  nothing shows as `tools used: none`.

Tasks do not get a tool that `--disabled-tools` or `--enabled-tools` withholds
from the run.

A plan with only read-only specialists runs without asking. Tasks that can make
changes get what the session itself has inside the sandbox: they edit files in
the workspace and run sandboxed commands. While the sandbox is active such a
plan starts without asking, like a shell command does. Without it Zero asks
first and names those tasks, and `zero exec` denies the plan unless the run is
full-auto.

## Background State

Background specialist output is stored under:

```text
${XDG_DATA_HOME:-~/.local/share}/zero/background/
```

Each task has:

- `<task_id>.ndjson` for the child process stream output
- `<task_id>.json` for task metadata such as status, PID, parent session, and
  timestamps

Persisted metadata lets a new background manager instance read completed task
output or stop a still-running task by id.

If Zero is restarted while a background task is still marked `running`, the new
manager marks that task `error` and clears its PID. This avoids sending
`TaskStop` to a stale PID that may now belong to an unrelated process.

## Recovering an Interrupted Overwrite

Zero writes and flushes a complete temporary file before publishing an overwrite,
so a write failure before publication leaves the existing manifest unchanged
instead of truncating it. On Unix, publication uses a same-directory rename and
preserves the existing file's permission bits.

On Windows, Zero uses `ReplaceFileW` to preserve the destination DACL instead of
silently replacing it with the temporary file's inherited DACL. `ReplaceFileW`
is not observer-atomic: another process can briefly observe the destination path
as absent during replacement. Zero serializes specialist loads and managed
mutations within one process, but cannot synchronize external processes or
editors.

Windows errors 1176 (`ERROR_UNABLE_TO_MOVE_REPLACEMENT`) and 1177
(`ERROR_UNABLE_TO_MOVE_REPLACEMENT_2`) are partial replacement failures. With
Zero's managed backup, 1176 leaves the original names intact and needs no manual
recovery. For 1177, Zero has moved the original aside and tries to move it back.
That rollback almost always succeeds, and the failed write changes nothing.

If the rollback itself fails — typically because another process is holding a
lock on the file — the original is not lost, but it is left under a name Zero
does not read:

```text
<specialist dir>/.zero-replace-<random>.backup
```

Only `*.md` files are loaded as specialists, so until that file is renamed the
specialist will not appear in `zero specialist list` or resolve by name. Zero's
error message includes both the backup path and destination path. Recover by
closing whatever holds the lock and renaming the backup back:

```powershell
Move-Item .zero-replace-<random>.backup <name>.md
```

A `.zero-replace-*.backup` can also linger after a *successful* overwrite if the
backup could not be deleted afterward. That case is reported as a warning rather
than an error — the new manifest is already in place, and the leftover file is
safe to delete.
