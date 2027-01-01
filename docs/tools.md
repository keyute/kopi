# Tools

| Tool | What it does |
| --- | --- |
| `Read`, `Write`, `Edit`, `Glob`, `Grep`, `LS` | [File tools](#file-tools) |
| `Bash` | [Runs a command](#bash), in the [sandbox](sandbox.md) by default |
| `Agent`, `SendMessage` | [Start and message a subagent](subagents.md); present only when you define one |
| `Workflow` | [Runs a script of agents](workflows.md) |
| `TaskList` | Lists running [background tasks](#background-tasks) |
| `TaskStop` | Stops a [background task](#background-tasks) |
| `TaskWait` | Yields while [background tasks](#background-tasks) run |
| `AskUserQuestion`, `ExitPlanMode` | [Ask you a question or for plan approval](#askuserquestion) (fullscreen only) |
| `WebFetch`, `WebSearch` | [Read a page or search the web](#webfetch) through `smallModel` |
| `Skill` | Loads a [skill](skills.md); present when one is loaded |
| `ToolSearch` | Loads an [MCP tool](mcp.md#toolsearch); present when a server is configured |
| `StructuredOutput` | Returns a [workflow agent's](workflows.md#the-script) result when its call sets a `schema` |

Which of them run, ask or are refused is set by [permissions](permissions.md).

## Modes

Sessions are in plan or execute mode. Only you switch: `/plan`, `/execute`, Shift+Tab, or approving a plan with [`ExitPlanMode`](#exitplanmode). Every session, `/new` and `/resume` included, starts in the configured [`mode`](configuration.md#mode); `--mode` overrides it.

In plan mode the agent looks but does not change your work:

- It can read, search, start subagents and workflows, and use MCP tools marked read-only.
- `Write` and `Edit` reach only the session's [plan file](#exitplanmode).
- Sandboxed `Bash` cannot write the workspace. `Bash` [outside the sandbox](sandbox.md#outside-the-sandbox) follows the same [rules](permissions.md#precedence) as in execute mode, so a command that you, an allow rule or the classifier lets run can write.

## File tools

The workspace is the start directory plus directories added with [`/add-dir`](usage.md#add-dir-and-remove-dir) or `--add-dir`. Relative paths mean the start directory; a file in an added directory is named by its absolute path. All six file tools refuse a path outside the workspace, except the plan file and saved output below. `/add-dir` refuses a path that does not exist, is not a directory, is already in the workspace, is Kopi's home or inside it, or is `/` on Linux with the sandbox on.

- `Read` takes text files and images (PNG, JPEG, GIF or WebP, up to 20 MiB). It refuses other binary files, and absolute symlinks even inside the start directory.
- `Glob` and `Grep` skip symlinks, `.git` and what a `.gitignore` in the start directory or below ignores, unless the agent names a path inside it.
- `Edit` refuses a file over 10 MiB.
- Kopi's home is off limits. `Read`, `Write` and `Edit` refuse it, paths there that do not exist yet included, except the session's [plan file](#exitplanmode) and, for `Read` and `Grep`, [saved output](#saved-output). Otherwise `Glob`, `Grep` and `LS` refuse it and leave it out of what they search or list.
- These checks have gaps: a hard link into Kopi's home, or a credential copied out of it, is readable, whether Kopi's home exists can be observed (and if it cannot be inspected, all reads are refused), `Write` replaces a file without checking whether it changed, and another process can change a file between `Edit`'s check and its replace or move a directory while `Write` or `Edit` works in it. They are not an OS boundary, and the [sandbox](sandbox.md) confines only `Bash`.

## Bash

- Runs `bash -c` (`/bin/sh` without `bash` on `PATH`) in the start directory with Kopi's environment. Every call is a fresh shell with no input; `cd` and variables do not persist.
- `timeout` defaults to 120000 ms, at most 600000 ms. A foreground command still running at its `timeout` moves to the background for the main agent but is stopped for a subagent or workflow agent.
- A command started with `run_in_background: true` or moved with the [`background`](configuration.md#keys) key runs as a [background task](#background-tasks). A [subagent](subagents.md) can start one only with `run_in_background: true`.
- Returns stdout and stderr combined; long output is [saved to a file](#saved-output). A non-zero exit is an error reporting the code.
- Runs in the [sandbox](sandbox.md) unless the call sets `unsandboxed`, which is offered only when sandboxed and `sandbox.allowUnsandboxed` is true. Such a call follows the rules for [`Bash` outside the sandbox](sandbox.md#outside-the-sandbox).

## Saved output

Long output of commands and MCP tools is cut to its first and last 15,000 bytes. The whole of it, up to 64 MiB, is saved under `outputs/` in Kopi's home, where the agent can `Read` and `Grep` it without asking by default. A session's subagents and workflow agents share its saved output. Files older than a week are removed at start.

## Background tasks

Tasks are background commands (yours included), [subagents](subagents.md) and [workflows](workflows.md), numbered `t1`, `t2`, … per run. They have no time limit, and a command keeps the sandbox profile of the mode it started in.

- `/tasks` shows the session's background tasks, even from a subagent's view. A subagent's running commands appear beneath it. An ended subagent stays above its commands until the last one ends, then moves under **Finished**. Finished tasks are listed most recently ended first. Esc closes the list.
  - Enter opens a command's output, with its task ID and owner in the header. To stop a running command, choose `Stop`. Esc returns to the list.
  - To stop a running subagent or an entire workflow, select it in the list and press [`stop-agent`](configuration.md#keys) (`x` by default) instead of Enter.
  - Enter on a subagent opens its [view](subagents.md#views). Open `main` to return to the main transcript; Esc interrupts the subagent's turn instead.
  - Enter on a workflow opens its [progress dialog](workflows.md#progress-dialog). There, Enter views the selected workflow agent, and `stop-agent` stops only that agent. Esc returns from the agent's view to the progress dialog.
- `TaskList()` takes no arguments. It lists running tasks with their id, name, owner and [output path](#saved-output) when available. The main agent can list and stop any task; a subagent can list and stop only its own background commands.
- `TaskStop` stops a subagent or workflow, or kills a background command's process group (on Windows, only the shell), whatever mode it started in.

A background command runs until it exits, is explicitly stopped or the session ends, even if its subagent finishes, is stopped or is continued with `SendMessage`. Tasks stop on exit, on `/new` or `/resume`, and at the end of `kopi -p`. They do not survive a restart. Outside the Linux sandbox, a process a command leaves running (`cmd &`) can outlive its task, and a running command can outlive Kopi if Kopi is killed. In the Linux sandbox everything a command starts ends with it or with Kopi.

Only the owning agent gets a command's completion notice: its status and last 20 non-empty output lines. A subagent's command never wakes the main agent. If the subagent has finished, its notice is held until it continues. The main agent still gets a subagent's final message or a workflow's returned value with [the errors it turned into `null`](workflows.md#the-script), or its error.

`TaskWait` ends the main agent's turn while a subagent, a workflow or, in the fullscreen interface, a command that does not belong to a subagent runs. The task's end or your next message starts the next turn. A subagent yields until one of its own background commands ends or it gets new input. It stays running while it waits, including in [print mode](usage.md#print-mode); stopping the subagent interrupts the wait.

## AskUserQuestion

Asks you one to four questions and waits. A question has two to four options and may allow several answers; every question also ends with a `Type something.` row, and Tab adds a note to the focused option. Esc or Ctrl+C dismisses the questions and stops the turn. Fullscreen only.

## ExitPlanMode

In plan mode, shows the session's plan and asks `Approve this plan?` with `Yes` and `No`. Fullscreen only.

- Each root session has a plan file, `plans/<session id>.md` in Kopi's home, kept on resume and never deleted. The model writes it with `Write` and `Edit`. `Read`, `Write` and `Edit` reach it in both modes without asking by default; [rules](permissions.md#precedence) still apply.
- `Yes` switches to execute mode and the turn continues. `No` takes typed feedback; the model stays in plan mode and can revise and ask again. A blank `No` or Esc dismisses the plan and stops the turn.
- The [`edit-plan`](configuration.md#keys) key in the dialog, and `/plan open` any time, open the plan file in `$VISUAL`, else `$EDITOR`.
- A deny rule removes it; a bare ask rule naming it or `*` makes it ask for approval. [Subagents](subagents.md#what-a-subagent-gets) never get it or the plan file, and `Bash` in the [sandbox](sandbox.md) cannot reach it.

## WebFetch

Fetches one http or https page on a public host. The call's prompt and the page text go to the provider of [`smallModel`](configuration.md#smallmodel), which answers; the main model gets the answer and the final URL, not the page. It asks by default in both modes.

- Limits: page size 5 MiB, fetch time 30 seconds, up to 100,000 characters of page text sent to the model from the optional `offset` (default 0), and 5 redirects on the same host; a redirect to another host is returned for the model to fetch anew.
- HTML becomes markdown from its main content. Text, JSON and XML pass through. Other content types, PDFs and images included, are refused. Pages are fetched without JavaScript.
- Refused: `localhost`, names without a dot, `.localhost`, `.local` and `.internal` names, and non-public addresses, including ones a name resolves to.
- It connects directly: it ignores `HTTP_PROXY` and `HTTPS_PROXY`, and `sandbox.network` and `sandbox.allowDomains` do not govern it.

## WebSearch

The query goes to the provider of `smallModel`, which searches with its built-in search and answers. The main model gets the answer and a `Sources:` list of up to 20 pages. It asks by default in both modes.

`WebSearch` is offered only while the model speaks one of these APIs: OpenAI Responses (also Azure and Codex), Anthropic Messages or Google Generative AI. This is decided at session open and, for the main session, on `/model`; a running subagent or workflow agent keeps what it opened with. Chat-completions providers, Bedrock, Vertex and Mistral get none, and an endpoint speaking a listed API without the hosted tool fails at call time.
