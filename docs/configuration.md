# Configuration

Kopi keeps all its state in its home: `$KOPI_HOME`, default `~/.kopi`. Settings come from the defaults, then `config.json` in that home, then flags; a later one wins. There is no project `config.json`. `kopi config` shows each value and where it came from. Unknown keys are rejected.

Print mode logs to stderr, the fullscreen interface to `kopi.log`.

## Home

| Entry | Holds |
| --- | --- |
| `config.json` | Your configuration; Kopi never writes it |
| `AGENTS.md` | Instruction file, see [trust](trust.md#home-agentsmd) |
| `trust.json` | Folder [trust](trust.md#folder-trust) decisions; Kopi writes it |
| `history.jsonl` | Fullscreen input history per working directory |
| `skills/` | Your [skills](skills.md) |
| `agents/` | Your [subagents](subagents.md), one Markdown file each |
| `themes/` | Your [themes](#theme), `<name>.json` |
| `plans/` | One [plan file](tools.md#exitplanmode) per session; never deleted |
| `outputs/` | [Saved tool output](tools.md#saved-output), one folder per session |
| `images/` | Pasted images, removed after a day |
| `sandbox/` | Linux placeholders, see [sandbox](sandbox.md#linux-placeholders) |
| `kopi.log` | Fullscreen log |
| `installation_id` | Installation UUID, created when a sign-in first asks; see [identity](providers.md#identity) |
| `runtime/` | Credentials, sessions and the model catalog, see [models](providers.md#models) |

## Top-level keys

| Key | Meaning |
| --- | --- |
| `version` | `1` |
| `model` | `provider/id` of the model, optional, see [`model`](#model) |
| `mode` | Mode sessions start in, see [`mode`](#mode) |
| `effort` | Reasoning effort every main session opens at, see [`effort`](#effort) |
| `smallModel` | Model that answers `WebFetch` and `WebSearch` and writes session titles, see [`smallModel`](#smallmodel) |
| `instructionFallbacks` | Fallback names for project instruction files, see [`instructionFallbacks`](#instructionfallbacks) |
| `skills` | `skills.prefix`, see [`skills.prefix`](#skillsprefix) |
| `workflows` | `workflows.model`, `workflows.maxWorkflows` and `workflows.maxAgents`, see [workflows](workflows.md#configuration) |
| `keys` | Key bindings for fullscreen actions, see [Keys](#keys) |
| `statusline` | Entries in the [status line](#status-line-and-rows) |
| `rows` | Entries in [footer and workflow agent rows](#status-line-and-rows) |
| `theme` | Colour themes, see [Theme](#theme) |
| `terminal` | What Kopi tells the terminal, see [Terminal](#terminal) |
| `permissions` | Allow, ask and deny rules, see [permissions](permissions.md#rules) |
| `classifier` | Reviewer of calls that would ask, see [permissions](permissions.md#classifier) |
| `sandbox` | The OS sandbox `Bash` runs in, see [sandbox](sandbox.md#configuration) |
| `mcpServers` | MCP servers, see [MCP](mcp.md) |

## `model`

The model of the session, as `provider/id`. `--model` overrides it; [`/model`](usage.md#commands) switches it until Kopi exits. For a model Kopi does not know yet, see [models](providers.md#models).

Unset, each start uses the default model of a provider with a credential, environment credentials included, and a notice names it. With credentials for several providers, the runtime's order decides; set `model` to pin one. With no credential, the fullscreen interface asks which provider to log in to, and print mode fails with a hint to run `kopi login`.

Every other model key only picks a model: unset, it uses the session model and follows `/model`. All are checked at start. A value that is not `provider/id` fails. An unknown model, or one whose provider has no credential, fails naming the provider, but only where the key's feature can run.

| Key | Picks the model of | Checked |
| --- | --- | --- |
| `smallModel` | `WebFetch`, `WebSearch` and session titles | Always |
| `classifier.model` | The [classifier](permissions.md#classifier) | When `classifier.enabled` |
| `workflows.model` | [Workflow](workflows.md#configuration) agents without a definition `model` | With no `Workflow` deny rule; in print mode, only with a bare `Workflow` or `*` allow rule |
| A [subagent](subagents.md#format) definition's `model` | That subagent | With no `Agent` deny rule, or when `workflows.model` would be checked |

## `mode`

`plan` (default) or `execute`: the mode sessions start in, see [modes](tools.md#modes).

## `effort`

`off`, `minimal`, `low`, `medium` (default), `high`, `xhigh` or `max`: the reasoning effort every main session opens at, new or resumed. `--effort` overrides it; [`/effort`](usage.md#commands) replaces it until Kopi exits. A level the model lacks is clamped to the nearest it has. On a model that does not reason, `/effort` changes nothing; switch to a reasoning model first. [Subagents](subagents.md) use their definition's `effort`. A wrong value fails at start.

## `smallModel`

`provider/id` of the model that answers `WebFetch` and `WebSearch` and writes the session title (see [terminal](usage.md#terminal)). Unset, all three use the session model. `WebSearch` is offered while that model has hosted search, see [`WebSearch`](tools.md#websearch).

## `instructionFallbacks`

File names tried in a directory with no `AGENTS.md`; the first present wins. Default `["CLAUDE.md"]`; `[]` turns the fallback off. Project instruction files load only in a trusted folder, see [trust](trust.md#project-instruction-files).

## `skills.prefix`

How skills are typed. Default `skill`, so `/skill:name`; lowercase letters, digits and hyphens. `""` types them as `/name`, and a skill named like a built-in command then cannot be typed.

## Keys

`keys` maps a fullscreen action to a list of key strings; setting an action replaces its list. An unknown action, an empty list or a blank string stops Kopi at start. What each key does is in [usage](usage.md#keys).

| Action | Default |
| --- | --- |
| `submit` | `enter` |
| `newline` | `shift+enter`, `alt+enter`, `ctrl+j` |
| `send-now` | `ctrl+enter` |
| `interrupt` | `esc` |
| `cancel` | `ctrl+c` |
| `quit` | `ctrl+d` |
| `toggle-mode` | `shift+tab` |
| `background` | `ctrl+b` |
| `stop-agent` | `x` (stops the selected subagent or workflow in the [footer](subagents.md#agent-rows) or `/tasks`, or one agent in the [progress dialog](workflows.md#progress-dialog)) |
| `edit-plan` | `ctrl+g` |
| `paste` | `ctrl+v` |
| `history-prev`, `history-next` | `up`, `down` |
| `queue-edit` | `up` |
| `complete` | `tab` |
| `menu-up`, `menu-down` | `up`, `down` |
| `menu-close` | `esc` |
| `expand-all` | `ctrl+o` |
| `page-up`, `page-down` | `pgup`, `pgdown` |

## Status line and rows

The status line describes the open view and shared session state. Each row describes its own work regardless of which view is open. The footer shows up to five rows at a time.

### Default layouts

| Key | Where it appears | `left` | `right` |
| --- | --- | --- | --- |
| `statusline` | Status line | `["$model( $effort)", "$context", "$branch"]` | `["$compaction", "$shells", "$ultracode", "$sandbox", "$notice", "$mode"]` |
| `rows.main` | Main [footer row](subagents.md#agent-rows) | `["$agent"]` | `[]` |
| `rows.subagent` | Subagent [footer row](subagents.md#agent-rows) | `["$agent( › $description)", "$activity"]` | `["$shells", "$tools", "$elapsed"]` |
| `rows.workflow` | Workflow [footer row](workflows.md#footer-row) | `["workflow › $description", "$phase"]` | `["$bar", "$progress", "$failed", "$elapsed"]` |
| `rows.workflowAgent` | Agent list in the [workflow progress dialog](workflows.md#progress-dialog) only | `["$agent( › $description)", "$activity"]` | `["$tools", "$elapsed"]` |

### Formats

Setting `left` or `right` replaces that list. `separator` goes between entries (default ` · `); entries that draw nothing are dropped with their separator. Entries nearest the centre give way first when space runs out. A configured `$mode` stays visible when it fits.

| Written | Meaning |
| --- | --- |
| `$name` | A segment (letters, digits, `_`); draws nothing when it has nothing to show |
| `( … )` | Drawn only when a segment inside has something to show; groups nest |
| `\x` | The character `x`: `\$`, `\(`, `\)`, `\\` (in JSON, `"\\("`) |
| anything else | Drawn as written |

Each entry and group must name a segment available in that layout. Bare `"mode"`, unknown segments and unbalanced parentheses stop Kopi at start. For example, `$branch( $changes)` leaves out the space when there are no change counts.

### Model and usage segments

In the tables, **Status** means `statusline`; **Main**, **Subagent**, **Workflow** and **Dialog** mean `rows.main`, `rows.subagent`, `rows.workflow` and `rows.workflowAgent` respectively.

| Segment | Available in | Shows |
| --- | --- | --- |
| `$model` | Status, Main, Subagent, Dialog | Model |
| `$effort` | Status, Main, Subagent, Dialog | Reasoning level, if the model reasons |
| `$context` | Status, Main, Subagent, Dialog | Share of the context window used (`18.0%`), if known; warns from 90% of the compaction point |
| `$tokens` | Status, Main, Subagent, Dialog | Context size (`22.1k tokens`), if known |
| `$tools` | Status, Main, Subagent, Dialog | Tool calls made (`12 tools`), hidden at zero |
| `$cost` | Status, Main, Subagent, Dialog | Own requests only, excluding other agents and Kopi's own requests; hidden at zero |
| `$total` | Status | Whole-session cost, hidden at zero |
| `$compaction` | Status | `compacts at 91.8%` once `$context` warns; see [Models](providers.md#models) |
| `$limit_<window>` | Status | Share of the main provider's subscription window used (`12%`), if available |
| `$reset_<window>` | Status | When that window resets (`14:30`, `Wed 09:00`), if available |

Costs are list-price estimates, as in [`/usage`](usage.md#usage-1). `<window>` is `5h`, `wk`, `mo`, `mo_code`, `premium` or `chat`. Adding a limit or reset segment opts into provider usage calls; see [Plan limits](providers.md#plan-limits) for when Kopi calls the endpoint and what it sends.

### Agent and workflow segments

| Segment | Available in | Shows |
| --- | --- | --- |
| `$agent` | Main, Subagent, Dialog | Agent name only (`main` in Main); in Dialog, unlabelled calls show `reviewer #3` or `agent #3` without an agent type |
| `$description` | Subagent, Workflow, Dialog | Task label (up to 36 columns in Subagent), or what the workflow was started for in Workflow |
| `$activity` | Main, Subagent, Dialog | Current tool call after it has run for two seconds |
| `$elapsed` | Main, Subagent, Workflow, Dialog | Current turn time in Main and Subagent (hidden when idle); time since start in Workflow and Dialog (freezes when the agent finishes in Dialog) |
| `$state` | Subagent, Dialog | `running`, `completed`, `failed` or `stopped`; also `queued` in Dialog |
| `$id` | Subagent, Workflow | Task id (`t3`) |
| `$phase` | Workflow | Latest running call's phase, if any |
| `$bar` | Workflow | Progress bar: completed, failed, running, then queued calls |
| `$progress` | Workflow | Completed calls out of all calls (`5/9`) |
| `$failed` | Workflow | Calls that ended without completing (`1 failed`), hidden at zero |

In Dialog, without `$state`, `queued`, `failed` and `stopped` appear beside the marker.

### Workspace and session segments

| Segment | Available in | Shows |
| --- | --- | --- |
| `$cwd` | Status | Workspace start directory, home as `~` |
| `$branch` | Status | Git branch |
| `$changes` | Status | Lines added and removed against `HEAD` in tracked files (`+12 -3`), if any |
| `$mode` | Status | `plan` or `execute` |
| `$sandbox` | Status | `sandboxed` or `unsandboxed` when `Bash` is available; the default, not a call's override |
| `$notice` | Status | Transient hints such as `copied` |
| `$agents`, `$workflows` | Status | Running subagents and workflows (`2 agents`), hidden at zero |
| `$shells` | Status, Main, Subagent | Running background shells across the session in Status, or owned by the row in Main and Subagent; hidden at zero |
| `$own_shells` | Status | Running background shells owned by the open view, hidden at zero |
| `$ultracode` | Status | `ultracode` while `Workflow` is callable |

The main view owns your background commands, not subagents'. Adding `$changes` runs `git diff` unsandboxed, only in a [trusted](trust.md#folder-trust) Git start directory. Git can run clean or process filters set in the repository's or your Git config for files assigned to them by `.gitattributes`.

### Custom status segments

`statusline.segments` adds names (letters, digits, `_`) to the status line only. Each takes `text` or `command`, and an optional `color`: a [theme role](#theme), `#rgb`, `#rrggbb` or 0 to 255.

A command named in the layout runs unsandboxed with `sh -c` in the workspace, with a five-second timeout. It runs at start, on turn start and other status refreshes, and on an optional `interval` (such as `"30s"`, at least one second). It shows the first line of stdout and is hidden on failure or empty output.

```json
{
  "statusline": {
    "right": ["$load", "$mode"],
    "segments": {
      "load": { "command": "uptime | awk '{print $NF}'", "interval": "30s", "color": "muted" }
    }
  }
}
```

## Theme

`theme.dark` and `theme.light` name the theme for a dark or light terminal (defaults `catppuccin-mocha`, `catppuccin-latte`). Kopi follows dark/light changes where the terminal reports them (DEC mode 2031); elsewhere the start theme stays.

Built-in names: `catppuccin-mocha`, `catppuccin-latte`, `catppuccin-frappe`, `catppuccin-macchiato`, `gruvbox-dark`, `gruvbox-light`, `tokyonight-night`, `tokyonight-day`, `rose-pine`, `rose-pine-dawn`, `solarized-dark`, `solarized-light`, `dracula`, `ansi-dark` and `ansi-light`; the last two use the terminal's own 16 colours.

Any other name reads `themes/<name>.json` in Kopi's home:

- `base`: required, a built-in theme.
- `colors`: optional overrides by role: `accent`, `success`, `error`, `warning`, `muted`, `dim`, `text`, `userMessageBg` (shades your messages), `userCommandBg` (shades a `!` command and the input while you type one), `heading`, `link`, `code` (also colours plain code-block text) and `frame`. A colour is `#rgb`, `#rrggbb` or 0 to 255.
- `codeTheme`: optional Chroma style for code blocks.

An unknown theme, role, colour or style fails at start.

```json
{ "base": "dracula", "colors": { "accent": "#ff79c6", "dim": "244" }, "codeTheme": "monokai" }
```

## Terminal

| Key | Default | Effect |
| --- | --- | --- |
| `terminal.title` | `true` | Sets the terminal's title, see [usage](usage.md#terminal). `false` leaves the title alone and asks no model for a session name |
| `terminal.progress` | `false` | Shows the terminal's progress bar while working |
| `terminal.notifications` | `auto` | How Kopi notifies you while the terminal is unfocused: `osc9` (desktop notification), `bell` or `off` |

`auto` sends OSC 9 when `TERM_PROGRAM` is `ghostty`, `iTerm.app`, `WarpTerminal` or `WezTerm`, or `TERM` is `xterm-kitty` or `xterm-ghostty`; the bell otherwise, including under tmux. Any other value stops Kopi at start.
