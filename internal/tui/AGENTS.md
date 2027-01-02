# internal/tui rules

These are the rules for adding something.

## Layout

- Only `place()` hands out a session screen's rows. A new part is a new step in its order and draws within the rows it is given.
- Nothing handles, tests or reviews a terminal narrower than `minWidth`.
- A new on-screen state joins the list in `TestScreenProperties`.

## Character

- Be functional by default. Greetings and optional read-only views can show personality when the metaphor fits. Keep labels literal and decisions, work, errors and repeated feedback plain.
- Decoration yields to content, stays out of copy and adds no interaction, scrolling or separate layout system.

## Dialogs

- A new dialog is a type implementing `prompt`, a `promptKind` and one `open` call. Only `front()` decides which shows; no other code tests a prompt's kind to decide that.
- A prompt fills a `dialog`'s slots and formats its own content. `dialog.lines` owns fitting, scrolling and hint order. Presentation changes appearance, not interaction. Drawing and input use the same bounds from `place()`.
- A prompt keeps what it renders per width and theme, so a frame's cost does not grow with the content.
- A prompt for a request closes only on that request's own `…Ended` event, never on `TurnEnd` or `SessionChanged`.
- A hint is `<key> to <verb>`, from `binding` where a binding names the key. Every dialog names its way out, last. A key is named only while it acts.

## Rows

- Only `outline` places a line, `step` columns past the text it sits under. A tool's `Display` gives text flush left.
- Only `callLine` and `callBody` decide what a call shows in each state, alone or in a group.
- Arguments are drawn for a person (`tool.ArgsPreview`), never as JSON. None is left out because the title seems to show it.
- A colour is a neutral or a signal: `text` for what a row is, `muted` for content on request or running, `dim` for detail; green success, yellow a person or rule saying no, red a failure that ran. No accent on a row. Only shell output (`Bash`, `!` and command tasks) can override `muted` with a validated, re-emitted ANSI foreground; each row resets it.
- State never rests on the step between two neutrals. A running operation carries a spinner in its marker cell, in the marker's own colour. Group summaries never spin. Every spinner draws the frame of the model's animation timestamp, including on non-tick redraws; the bubbles spinner only ticks.
- The function that places text records its span. Selection and copy read spans, never what a cell holds.

## Footers

- The status line describes the open view and shared session state. Each row describes its own work.
- Default to what helps users orient or act. Repeat information only for a different purpose.
- Put identity first in default rows. Only the row fitter decides what shrinks or disappears.

## Markdown

- goldmark parses, `markdown.go` draws. Something new is a new case in `block`, `inline` or `code`, never a pass over the text or the rows. `TestMarkdownProperties` holds every case.

## Live state

- What a row shows of running work arrives as an event's field and lives in the transcript. The TUI parses none of it from result text and keeps no copy.
- A call for which `Call.Clocked` holds is drawn on every tick and never cached; a settled one is cached.
- Only `tick()` starts the spinner's tick. A tick advances the animation timestamp; elapsed time and delays use the current time, subtracting the exact start before rounding. No tick compares against a remembered time to decide whether to draw, except the workflow dialog's cache.
- Running output is cut once at its source and once on screen, by `tailRows`.
- Text and rows that would flash are held back for `hintDelay`; a marker is not. Only `due` compares against `hintDelay`, and a delay counts from when the thing first became active, never from a change of phase. A user command's `running` label and live output show immediately; only the running elapsed time and key hints wait.
- A key that acts on a command is named on that command's row, never on the working row.
- Only `relayout` tests for a held drag to skip a redraw.
