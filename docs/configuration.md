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
| `statusline` | Status line entries, see [Status line](#status-line) |
| `rows` | Entries of the rows under the status line, see [Rows](#rows) |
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
| `stop-agent` | `x` (stops the selected subagent or workflow in the [agent rows](subagents.md#agent-rows), `/tasks` or a progress dialog) |
| `edit-plan` | `ctrl+g` |
| `paste` | `ctrl+v` |
| `history-prev`, `history-next` | `up`, `down` |
| `queue-edit` | `up` |
| `complete` | `tab` |
| `menu-up`, `menu-down` | `up`, `down` |
| `menu-close` | `esc` |
| `expand-all` | `ctrl+o` |
| `page-up`, `page-down` | `pgup`, `pgdown` |

## Status line

The status line describes the open view and shared session state. `statusline` has `left` and `right` lists of entries. Each entry is a [format](#formats) naming built-in segments or your own `segments`. `separator` goes between entries (default ` · `); an entry that draws nothing is dropped with its separator.

Defaults: left `$model( $effort)`, `$context`, `$branch`; right `$compaction`, `$shells`, `$ultracode`, `$sandbox`, `$notice`, `$mode`. A `right` list you set replaces the default, so it must name `$compaction` to show it.

When space runs out, entries nearest the centre give way first. Put important entries first on the left and last on the right. A configured `$mode` entry stays visible when it fits.

### Formats

`statusline` and [`rows`](#rows) entries use a subset of starship's format syntax:

| Written | Meaning |
| --- | --- |
| `$name` | A segment (letters, digits, `_`); draws nothing when it has nothing to show |
| `( … )` | Drawn only when a segment inside has something to show; groups nest |
| `\x` | The character `x`: `\$`, `\(`, `\)`, `\\` (in JSON, `"\\("`) |
| anything else | Drawn as written |

Every entry and group must name a segment; a bare `"mode"` is an error, as is an unknown segment or an unbalanced parenthesis, and errors stop Kopi at start. `$branch( $changes)` draws `main +12 -3` when counts are available, `main` without counts, and nothing outside a repository.

### Segments

| Segment | Shows |
| --- | --- |
| `model` | Model |
| `context` | Share of the context window in use (`18.0%`); absent until known |
| `compaction` | `compacts at 91.8%`, once the context is at 90% of the point where Kopi compacts, see [Models](providers.md#models); absent otherwise. `context` turns the warning colour at the same point |
| `branch` | Git branch |
| `mode` | `plan` or `execute` |
| `effort` | Reasoning level in use; absent when the model does not reason |
| `tools` | Tool calls made (`12 tools`); absent until the first |
| `tokens` | Context size (`22.1k tokens`); absent until known |
| `cost` | Cost of the open view's own requests, without its subagents or Kopi's own requests (`$0.42`); absent while zero |
| `total` | Cost of the whole session (`$1.87`), as [`/usage`](usage.md#usage-1) totals it; absent while zero |
| `limit_<window>` | Share of a subscription usage window used (`12%`), see [Plan limits](providers.md#plan-limits) |
| `reset_<window>` | When that window resets (`14:30`, `Wed 09:00`) |
| `cwd` | The workspace, home as `~` |
| `notice` | Transient hints such as `copied` |
| `sandbox` | `sandboxed` or `unsandboxed` when `Bash` is available; the default, not a call that sets `unsandboxed` |
| `agents`, `workflows` | Running subagents and workflows (`2 agents`); absent at none |
| `shells` | Running background shells across the whole session (`2 shells`); absent at none |
| `own_shells` | Running background shells owned by the open view; absent at none. In the main view this includes your background commands, but not subagents' |
| `ultracode` | `ultracode` while `Workflow` is callable; absent otherwise |
| `changes` | Lines added and removed against `HEAD` in tracked files (`+12 -3`); absent with none, outside a repository and with no commit |

- `model`, `effort`, `context`, `compaction`, `tokens`, `tools` and `cost` follow the open view; `total` is always the whole session. `cost` and `total` are list-price estimates, see [`/usage`](usage.md#usage-1).
- `<window>` is `5h`, `wk`, `mo`, `mo_code`, `premium` or `chat`; [Plan limits](providers.md#plan-limits) lists which providers have which. These segments are not in the default layout, and naming one makes Kopi call the provider's usage endpoint.
- `changes` is opt-in and runs only when the start directory is [trusted](trust.md#folder-trust) and in a Git repository. Naming it makes Kopi run `git diff` unsandboxed. Git can run clean or process filters configured in the repository's or your Git config for files assigned to them by `.gitattributes`. Untracked files are not counted.

A `segments` entry has a name (letters, digits, `_`), either `text` or `command`, and an optional `color`: a theme role such as `accent`, `#rgb`, `#rrggbb` or 0 to 255. A `command` runs with `sh -c` in the workspace, unsandboxed, with a 5 second timeout: at start, when a turn starts, on every status refresh and on an optional `interval` (`"30s"`, at least 1s). It shows the first line of stdout, and is hidden while the command fails or prints nothing.

```json
{ "statusline": { "right": ["$load", "$mode"],
    "segments": { "load": { "command": "uptime | awk '{print $NF}'", "interval": "30s", "color": "muted" } } } }
```

## Rows

Each row below the status line describes its own work, regardless of the open view. `rows.main` and `rows.subagent` configure the [agent rows](subagents.md#agent-rows); `rows.workflow` configures a [workflow](workflows.md#footer-row)'s row. Each kind has `left` and `right` lists and its own `separator` (default ` · `). Entries use the status line's [format syntax](#formats) and give way in the same order. There are no user-defined row segments. At most five rows show.

### `rows.main`

Defaults: left `$agent`; right empty. The available segments are the same as for [`rows.subagent`](#rowssubagent) except `state` and `id`, which are rejected. `$agent` shows `main`, and `$shells` counts only the main session's background shells, including your background commands.

```json
{"rows":{"main":{"left":["$agent","$activity"],"right":["$context","$elapsed"]}}}
```

### `rows.subagent`

Defaults: left `$agent`, `$activity`; right `$shells`, `$tools`, `$elapsed`.

| Segment | Shows |
| --- | --- |
| `agent` | Name and description cut to 36 columns (`explorer › Find the config loader`) |
| `shells` | This subagent's running background shells; absent at none |
| `tokens` | Context size (`22.1k tokens`); absent until known |
| `model` | Model |
| `effort` | Reasoning level in use; absent when the model does not reason |
| `context` | Share of the context window in use (`18.0%`); absent until known |
| `tools` | Tool calls made; absent until the first |
| `cost` | Estimated cost; absent while zero |
| `elapsed` | Current turn's run time; absent while idle |
| `state` | `running`, `completed`, `failed` or `stopped` |
| `activity` | The tool call running now, once it has lasted two seconds; absent when none |
| `id` | The task id (`t3`) |

### `rows.workflow`

Defaults: left `workflow › $description`, `$phase`; right `$bar`, `$progress`, `$failed`, `$elapsed`.

| Segment | Shows |
| --- | --- |
| `description` | What the workflow was started for |
| `bar` | Progress bar of the calls: completed, failed, running, then queued |
| `progress` | Completed calls of all calls (`5/9`) |
| `failed` | Calls that ended without completing (`1 failed`); absent at none |
| `phase` | The latest running call's phase; absent when none |
| `elapsed` | Time since the workflow started |
| `id` | The task id (`t3`) |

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
