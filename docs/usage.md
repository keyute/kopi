# Usage

## Running

```sh
kopi
kopi -c    # continue the latest session in this directory
kopi -r <id>
kopi -p "explain main.go"
kopi --mode execute --allowed-tools "Edit(docs/**)" -p "fix the typos in docs"
git diff | kopi -p "review this"
kopi version
```

With stdin and stdout both terminals and no `-p`, Kopi opens the fullscreen interface. Otherwise it runs [print mode](#print-mode): one prompt, one response, then it exits.

| Flag | Short | Argument | Effect |
| --- | --- | --- | --- |
| `--continue` | `-c` | | Continue the latest session in this directory |
| `--resume` | `-r` | `<id>` | Resume the session with this id |
| `--print` | `-p` | | Print the response to one prompt and exit, see [Print mode](#print-mode) |
| `--output-format` | | `<format>` | `text` (default) or `stream-json`; needs `-p`, see [Print mode](#print-mode) |
| `--model` | | `<provider/id>` | Model for one run, see [`model`](configuration.md#model) |
| `--effort` | | `<level>` | Reasoning effort for one run, see [`effort`](configuration.md#effort) |
| `--mode` | | `<mode>` | Mode sessions start in, see [modes](tools.md#modes) |
| `--allowed-tools` | | `<rules>` | Permission rules to allow, comma-separated or repeated, see [rules](permissions.md#rules) |
| `--disallowed-tools` | | `<rules>` | Permission rules to deny, comma-separated or repeated |
| `--add-dir` | | `<path>` | Add a directory to the [workspace](tools.md#file-tools) like [`/add-dir`](#add-dir-and-remove-dir); repeatable |
| `--trust` | | | Trust the start directory for one run, see [trust](trust.md#folder-trust) |
| `--log-level` | | `<level>` | Level of `kopi.log` and, in print mode, stderr: `debug`, `info`, `warn` (default) or `error` |

The prompt is the argument, piped stdin, or both (stdin, a blank line, then the argument). It is sent as written, never run as a command; a [skill](skills.md) it names is loaded. `-c` and `-r` work with `-p`. A resumed session runs on this run's [model](configuration.md#model) and [effort](configuration.md#effort), not the ones it last ran with. On exit from a session with messages, the fullscreen interface prints the resume command.

A path `--add-dir` cannot add stops the start. For `kopi mcp list` see [MCP](mcp.md#kopi-mcp-list).

## Print mode

Print mode is the fullscreen interface with no one at the terminal and one prompt to run. `--output-format text`, the default, prints only the reply's final message; `--output-format stream-json` prints the run as JSON lines instead, as things happen. Ctrl+C interrupts the turn, and a failed or interrupted turn exits with status 1. The JSON lines look like this:

```json
{"type":"init","kopi_version":"v0.6.0","session_id":"…","model":"anthropic/…","mode":"execute"}
{"type":"tool","name":"Bash","title":"Run task lint","status":"ok"}
{"type":"retry","attempt":1,"max":3,"reason":"overloaded"}
{"type":"result","status":"completed","result":"Fixed 3 lint errors…","duration_ms":41200,"usage":{"input":1200,"output":340,"cache_read":9000,"cache_write":0},"cost_usd":0.18}
```

- `init` comes first, `result` last. `result` is also written for a failed or interrupted run, with `status` `failed` or `interrupted` and an `error`; the exit status stays as above. A start that fails before the session opens writes no lines.
- `tool` is written when a call ends. `status` is `ok`, `failed`, `denied` or `interrupted`. A line carries what the call's row in the transcript shows, never the full result: its `title`, in the form a [row](#transcript) has before it succeeds, which can include a command, a path or an MCP call's arguments, and for a call that did not succeed a one-line `summary` of why, which can be the tool's own error text. Mind who can read the log of a public CI run.
- `retry` is written when the provider request is retried, and `error` for an error the run reports on the way.
- `agent` is on a `tool`, `retry` or `error` line that comes from a subagent or workflow agent rather than the main session: a subagent's task id or a workflow agent's session id.
- `usage` and `cost_usd` are the session's totals, as [`/usage`](#usage-1) shows them.

`kopi -p --output-format stream-json "prompt" | jq -r 'select(.type=="result").result'` prints the reply.

In print mode tools, rules, the sandbox, subagents, workflows and MCP servers are the same, with these differences:

- A call that would ask is denied, including one an ask rule matches and one the [classifier](permissions.md#classifier) leaves to you. The classifier, where enabled, still answers.
- `AskUserQuestion` and `ExitPlanMode` are not offered.
- An undecided folder stays untrusted unless you pass `--trust`, and a missing credential fails the start.
- Nothing in the prompt is a command: a `!` line, `/btw`, `ultracode` or `ultrathink` has no effect. Set the mode, effort, directories and rules with `mode`, `effort` or `--effort`, `--add-dir` and `--allowed-tools`.
- It waits up to 10 seconds for [MCP servers](mcp.md#startup) before the prompt.
- It ends when the turn has ended and no subagent or workflow it started still runs. A [background command](tools.md#background-tasks) does not hold the run on its own; one still running at exit is stopped.

## Commands

| Command | Effect |
| --- | --- |
| `/plan` | Switch to plan mode |
| `/plan open` | Open the session's [plan file](tools.md#exitplanmode) in `$VISUAL`, else `$EDITOR` |
| `/execute` | Switch to execute mode |
| `/effort <level>` | Set the main agent's reasoning effort until Kopi exits |
| `/new` | Start a new session |
| `/resume <id>` | Resume a session by ID. Type `/resume` followed by a space to browse other sessions in this directory, newest first. The menu shows the title (or the first line of the first message, or the ID) and when the session was last updated. Filter by title, first line when there’s no title, or local date and time. |
| `/model <provider/id>` | Switch the model until Kopi exits |
| `/add-dir <path>` | Add a directory to the workspace |
| `/remove-dir <path>` | Remove an added directory |
| `/login <provider>` | Log in to a provider |
| `/logout <provider>` | Remove a provider's stored credential |
| `/tasks` | List, inspect and stop background tasks, [subagents](subagents.md) and [workflows](workflows.md); open a subagent's view or a workflow's [progress dialog](workflows.md#progress-dialog) |
| `/btw <question>` | Ask about the session so far, see [below](#btw) |
| `/compact [instructions]` | Summarise the conversation to free context, see [below](#compact) |
| `/usage` | Show context, [plan limits](providers.md#plan-limits), tokens and cost |
| `/copy` | Copy the last reply or one of its code blocks |
| `/skill:<name>` | Load a skill with the prompt ([skills](skills.md)) |
| `/quit` | Exit |
| `//text` | Send a prompt that starts with `/` |

`/effort` and `/model` leave `config.json` alone, and `/new` and `/resume` keep their choice. Effort carries over a `/model` clamped to the new model's levels. `/model` is refused while a turn runs, and a provider without a credential or an unknown model is an error. A running subagent keeps its model.

### /add-dir and /remove-dir

A directory stays in the [workspace](tools.md#file-tools) until `/remove-dir` removes it or Kopi exits; a restart drops it, so pass `--add-dir` again. [Trust](trust.md#added-directories) decides what an added directory contributes. An added directory supplies no skills, `.mcp.json` or `@` completion, and the status line's branch, changes and directory segments stay the start directory's. `/remove-dir` takes the path as added or its real path, never the start directory. Both work during a turn.

### ultrathink

The whole word `ultrathink`, in any case, in a prompt to the main agent raises its effort to the model's highest level until that turn ends. It works in the fullscreen interface only.

### /btw

`/btw <question>` answers a question about the session in a dialog, without interrupting the turn or joining the conversation. No tool runs. It sends the whole context once more, so it costs a request.

### /compact

`/compact [instructions]` replaces all but the latest messages with a summary, as [compaction](providers.md#models) does on its own; instructions steer the summary. It costs at least one request, and Esc stops it. It fails when the conversation is too short to summarise, as it is right after a compaction, and is refused while a turn runs. Prompts typed during it are sent once it is done, and come back to the input when it fails or is stopped.

### /usage

`/usage` opens a receipt over the session. Scroll the report with PgUp/PgDn or the mouse wheel over it. Press Esc to close it and return to the session. The report shows the context by part against the model's window, the [plan limits](providers.md#plan-limits) where Kopi reads them, and tokens, cost, cache use, time and compactions, with the last one's context size before and its summary's estimated size after.

Cost is each model's tokens at its listed price, not a subscription's bill. It covers the main session, subagents, workflow agents and Kopi's own model requests, and a resumed session keeps all of it. A `—` in place of a model's cost means Kopi knows no price for it; its tokens are counted but add nothing to the total. A provider's per-search fee for `WebSearch` is not counted.

A second table splits the total by what the requests were for: main (the session's own requests), agents (subagents and workflow agents), classifier (the permission classifier), web (`WebFetch` and `WebSearch`), and other (the session title and `/btw`), each with its cost and share of the total. A part with no cost is left out, and so is the table when all the cost is the main session's.

### /copy

`/copy` copies the last finished reply as markdown; when it has code blocks, a dialog picks the whole reply or one block.

## Keys

Bindings and their defaults are in [`keys`](configuration.md#keys). What they do:

- Enter sends the prompt or command, or queues it while a turn runs; Up at the top of the input pulls queued prompts back for editing. Ctrl+Enter stops the current response and continues the turn with the queued messages and the draft. Alt+Enter, Shift+Enter or Ctrl+J inserts a newline; Ctrl+Enter and Shift+Enter need a terminal that reports modified Enter.
- Esc interrupts the running turn, the main agent's or, in a [subagent's view](subagents.md#views), only that subagent's. Queued messages return to the input.
- Ctrl+C dismisses an open dialog, or clears the draft that holds a request back (below); otherwise it interrupts the turn, else stops your running command, else clears the draft, else a second press within two seconds exits. Ctrl+D exits when the input is empty.
- Shift+Tab switches between plan and execute. Ctrl+V pastes text or an image. Ctrl+O opens every group and row that opens, until pressed again.
- Ctrl+B moves the running foreground `Bash` command, or your running [command](#your-own-commands), to the background as a [task](tools.md#background-tasks).
- Ctrl+G, while an [`ExitPlanMode`](tools.md#exitplanmode) plan is open, opens the plan file in your editor.
- Down from the input's last line moves into the [footer rows](subagents.md#agent-rows). Up and Down choose; Enter opens a view or a [workflow progress dialog](workflows.md#progress-dialog). Esc or typing returns to the input.
- The mouse wheel or PgUp/PgDn scrolls the transcript, or an open dialog's body.

An approval, question or plan request that arrives while you have a draft waits: the working row says so, and the dialog opens once you send the draft or clear it. A draft of only spaces does not hold a request back.

`/new`, `/resume` and exit discard queued input.

## Transcript

Consecutive ordinary tool calls, including those waiting for approval, group as soon as the second starts, in start order regardless of outcome. [`AskUserQuestion`](tools.md#askuserquestion), [`ExitPlanMode`](tools.md#exitplanmode) and task completions stay on their own. A group shows its members while any call is running. Its title separates successes from failures, counting repeated calls on the same file once per action and outcome: `Read 3 files, failed to read 1 file, ran 2 commands`. Failures appear in red, even when folded. If there are more than four action clauses, the title keeps three, preferring failures, unsandboxed calls and changes in that order. It counts the omitted calls at the end, as in `and 8 other calls (3 failed)`. Running, denied, rejected and interrupted calls keep their own counts.

Each tool row says what the call does, `Run go test ./...`, and once it succeeds what it did, `Ran go test ./...`; a call that failed, was refused or did nothing keeps the first form. Once the call ends, only the title and any `↳` hint show by default. Open the row (see [Keys](#keys) and [Mouse](#mouse)) for more output, even on a failed call. `Edit` and `Write` rows open to the removed and added lines.

```text
• Ran go test ./...
  ↳ 84 lines
• Edited internal/app/app.go
  ↳ +3 -1
```

A call that did not succeed says why on its `↳` line: `rejected` (you answered `No` in the [approval dialog](permissions.md#approval-dialog)), `denied` (a rule, the mode, the classifier or a run that cannot ask refused it), `interrupted` or `failed`.

A running `Bash` call shows its newest output rows and `ctrl+b to background`. A command outside the [sandbox](sandbox.md#outside-the-sandbox) is marked in its row, `Ran (unsandboxed) npm i`. While `WebFetch` or `WebSearch` runs, its stage can appear beside the elapsed time, as in `↳ answering from page · 8s`. `WebSearch` shows only the stages the provider's stream reveals; otherwise the line shows elapsed time alone.

Output from `Bash`, `!` and shell tasks (including in `/tasks`) is muted unless the command emits an ANSI foreground colour. Backgrounds and other terminal styling are ignored. For example, `!printf '\033[32mgreen\033[0m then muted\n'` shows `green` in your terminal's ANSI green and `then muted` in Kopi's muted colour. Kopi does not force commands to emit colour.

When a turn shows its duration, it also shows the local finish time, as in `Worked for 41s · 14:32`. The finish time is not saved in session history.

A `sequenceDiagram` or `erDiagram` in a closed `mermaid` fence renders if it fits. Other diagram types, including flowcharts, show as code. Footnotes are not supported.

## Menus and highlighting

- `/` at the start lists commands and skills; a skill is filled in, not run. A space after a command lists its arguments. `/add-dir` lists directories only.
- `@` at the start or after a space lists files and directories under the start directory, leaving out `.git`, what a `.gitignore` there or below ignores, and Kopi's home. An `@path` is sent as written.
- Up and Down choose, Tab fills in, Esc closes the menu. Enter fills in a command that needs an argument and a file reference; it sends the input as typed when that already runs as it stands.

Known commands, skill commands and `@` references are highlighted.

## Your own commands

An input that starts with `!` runs the rest as a shell command of yours; a leading space makes it a prompt. The `!` replaces the prompt's `❯` in red, and Backspace at the start turns it back.

- It runs in the session's working directory with the [`Bash`](tools.md#bash) tool's shell, in both modes, outside the [sandbox](sandbox.md#outside-the-sandbox) and the [permission rules](permissions.md#limitations), with no time limit. Only the fullscreen interface runs them; from a subagent's view, one runs for the main session.
- It runs at once, even while the agent works; commands run one at a time, in order. The command's spinner, `running` label and newest output show as soon as they are available. Elapsed time and any applicable key hints appear once it has run for two seconds.
- The agent reads the result at its next step, or at once when idle, and replies. It gets the command, exit status, time and the same capped output a `Bash` result carries; long output is [saved](tools.md#saved-output).
- Ctrl+B moves the running command to the background as a [task](tools.md#background-tasks). Esc and Ctrl+C stop it when no turn runs, and drop those queued behind it. `/new`, `/resume` and exit stop it too.
- A `cd` does not reach the next command, and your shell's aliases and functions are not loaded.

## Mouse

Click a folded group, or a row that opens, on its title or `↳` line to open or close it. At the bottom of the transcript, opening the last item reveals as much as fits without scrolling its title off the top. If the expansion doesn't fit, scroll to the bottom to resume following new output. Drag in the transcript or the input to select text; it is copied on release, to the terminal (OSC 52) and the system clipboard. Double-click selects a word, triple-click a line. A copy leaves out Kopi's frame (bullets, quote bars, table rules) and does not restore markdown marks; [`/copy`](#copy) gives a reply's source. The terminal's modifier-drag selection (Shift, or Option in some terminals) still works.

## Paste and images

- A paste over 10 lines or 1000 characters collapses to `[paste #N +L lines]` and is sent in full.
- An absolute path to an image file pasted or dropped into the input, or a clipboard image, becomes `[image #N]` and is sent as an attachment: PNG, JPEG, GIF or WebP, up to 20 MiB.
- Clipboard images need `osascript` (macOS), `wl-paste` (Wayland) or `xclip` (X11).

## Terminal

In the fullscreen interface Kopi tells the terminal about the session; [`terminal`](configuration.md#terminal) sets the optional parts.

- Program status (OSC 7501), in terminals that read it: whether the session is idle, working, waiting for you, done or failed. Cleared on exit; no key turns it off.
- Tab title: `κ`, the session's title and the folder (`κ Fix flaky test · kopi.osc`). `terminal.title` turns it off. A session without a title gets one from its first prompt: the start of it goes to [`smallModel`](configuration.md#smallmodel), else the session model, unless `terminal.title` is off.
- Progress bar (OSC 9;4) while working, off unless `terminal.progress` is set.
- Notification, once, while the terminal is not focused, when the session waits for an approval, plan or answer, finishes or fails. `terminal.notifications` set to `off` turns it off. A terminal that sends no focus reports counts as focused and gets none; tmux needs `set -g focus-events on` and gets the bell.
- Resume command (OSC 7577): the terminal can run `kopi --resume <session id>` to bring the session back. It is sent only where the terminal sets `OSC7577_TOKEN`, and runs in the start directory with the `--model`, `--mode`, `--effort`, `--allowed-tools` and `--disallowed-tools` Kopi was started with. Added directories, `/model`, `/effort` and a mode you switched to are not carried, and the terminal runs it in a fresh environment, so `KOPI_HOME` and API keys must come from the shell's startup files.
