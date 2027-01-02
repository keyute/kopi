# Subagents

A subagent is another agent the main agent starts for one task. It has its own context, instructions, model and tools and sees only the prompt it is given. Only its final message returns, as its whole result.

## Format

A definition is a Markdown file with YAML frontmatter, one subagent per `*.md` file directly in `$KOPI_HOME/agents/` (default `~/.kopi/agents/`). Symlinks are followed. The body is the subagent's system prompt. Definitions load only from Kopi's home, not from a project, and are read once at startup. Kopi ships none, and with none there is no `Agent` or `SendMessage` tool.

```markdown
---
name: explorer
description: Searches the codebase and reports what it finds
effort: low
tools: [Read, Glob, Grep, LS]
mode: plan
---

You search the codebase to answer the question you are given.
Report file paths and line numbers.
```

| Field | Meaning |
| --- | --- |
| `name` | Required, one line |
| `description` | Required, one line; the main agent reads it to choose a subagent |
| `model` | `provider/id`; default: the session's model |
| `effort` | `off`, `minimal`, `low`, `medium`, `high`, `xhigh` or `max`; default `medium`, or the nearest level the model has |
| `tools` | List of tool names; default: every tool a subagent can have. MCP tools go by their full `mcp__…` name |
| `mode` | `plan` keeps the subagent in plan mode whatever the session's mode; omitted, it follows the session's mode |
| `instructions` | `false` leaves the instruction files out of the subagent's prompt and its [nested ones](trust.md#nested-instruction-files) out of its tool results; default `true` |

Kopi does not start, naming the file, on an unknown field, a missing or multi-line `name` or `description`, an unknown tool or empty `tools` list, a `mode` other than `plan`, a bad `model` or `effort`, or a duplicate name.

## Use

The main agent starts a subagent with `Agent`: a short description, the prompt and the subagent's name. Every subagent runs in the background, and the call returns at once with a task id such as `t3`. When it ends, the main agent is told its final message, and it can wait for that with [`TaskWait`](tools.md#background-tasks). At most 20 subagents run at once; their turns and time are unlimited.

- `SendMessage` sends a running subagent a further message by task id, which it reads when its current step ends. An ended one starts again with its earlier context and reports again. A bare `deny` rule for `SendMessage` removes it.
- `TaskStop` stops a subagent, and so does the [`stop-agent`](configuration.md#keys) key in `/tasks`, which also opens its view with Enter.
- Subagents are [background tasks](tools.md#background-tasks): they stop on `/new`, `/resume` and exit, and `kopi -p` waits for them and prints the reply that follows their results. They are not restored on resume, and their earlier task ids cannot be messaged.
- `/login` is refused while a subagent or [workflow](workflows.md) runs.
- A bare `Agent` in `deny` removes the subagent tools.

## What a subagent gets

- Its prompt is Kopi's own text, the definition's body, the instruction files (unless `instructions: false`), then what its MCP servers report.
- Its tools are the session's, or the `tools` list, but never `Agent`, `SendMessage`, `Workflow`, `AskUserQuestion` or `ExitPlanMode`; naming one in `tools` fails at start. So a subagent cannot start subagents. An MCP tool named in `tools` that is not available is left out without an error.
- `Bash`, `TaskList`, `TaskStop` and `TaskWait` follow the `tools` list and [permission rules](permissions.md#rules). See [background tasks](tools.md#background-tasks) for what a subagent can list, stop and wait for.
- It cannot reach the session's [plan file](tools.md#exitplanmode); its `Read` and `Grep` reach the session's [saved output](tools.md#saved-output), its own and others'.
- Directories added with [`/add-dir`](usage.md#add-dir-and-remove-dir) or `--add-dir` reach subagents and [workflow](workflows.md) agents; after `/remove-dir` their file tools lose the directory at once.

## Permissions

A subagent's calls follow the main agent's [permission rules](permissions.md#rules), workspace confinement and [sandbox](sandbox.md), including `unsandboxed` `Bash` calls [outside the sandbox](sandbox.md#outside-the-sandbox). In [print mode](usage.md#print-mode) a call that would ask is denied.

An approval dialog names the subagent and its task (`explorer t3 › …`); requests queue. `No` without a reason stops that subagent only; Esc on its dialog answers that way. `Yes, allow all edits this session` covers the main agent and its subagents.

## What you see

A launch and its end show as rows in the transcript; the end opens to the final reply. The subagent's transcript is saved under the session's directory and is not listed in `/resume`.

### Agent rows

While a subagent runs, rows show under the status line: `main`, then one per running subagent. Press Down from the last input line to reach them, then Enter to open a subagent's view or the [`stop-agent`](configuration.md#keys) key to stop it. [`rows.main`](configuration.md#rowsmain) and [`rows.subagent`](configuration.md#rowssubagent) set what each kind of row shows.

### Views

Opening a row replaces the transcript with that subagent's; open `main` to go back. `/new` and `/resume` drop subagent views.

- What you type goes to that subagent; an ended or stopped one starts again with its earlier context. The main agent does not see what you typed.
- Slash commands act on the main session.
- Esc and Ctrl+C stop the viewed subagent's run.

## Workflows

A [workflow's agents](workflows.md#workflow-agents) use these definitions by name but are not subagents.
