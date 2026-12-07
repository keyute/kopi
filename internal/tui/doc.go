// Package tui is the fullscreen terminal frontend: it passes composer input
// to the Controller and draws the transcript its events reduce to.
//
// The rules below hold across the package; a change keeps them or changes
// them here.
//
// # Layout
//
//   - Only `place()` in `model.go` hands out a session screen's rows, from
//     the terminal's height in one order. The transcript takes what is left.
//     A new part is a new step in that order.
//   - A part draws within the rows it is given. A cap on what a part asks for
//     (a third of the height for the composer, a dialog's body and the queue)
//     is not a grant.
//   - Kopi lays out for at least `minWidth` columns; a narrower terminal is
//     laid out as that wide and cuts what is past its edge. No drawer handles
//     a narrower terminal, and one is not a case to test or review for.
//   - A width that content shrinks (nesting, a table's columns, a label) is
//     floored where it is derived. A row that is one line is cut to the width
//     by its drawer.
//   - Something new on the screen adds its state to `TestScreenProperties`'
//     list, which holds every state to the height and the width at every
//     size and keeps the composer's text or a dialog's selected option on
//     screen.
//   - A session screen ends with a footer: the status line, with the agent
//     and workflow rows under it while any show. A dialog takes the footer's
//     place along with the input's, so its bottom rule is the last row of
//     whatever screen it is on.
//
// # Dialogs and prompts
//
//   - Which prompt is in front is decided only by `front()` in `prompt.go`:
//     the open prompt of the earliest kind, the first to arrive among them. A
//     covered prompt stays open. No other code tests a prompt's kind to
//     decide what shows or takes input.
//   - A prompt kind is one type implementing `prompt`, a `promptKind` and one
//     `open` call.
//   - A prompt fills a `dialog`'s slots and never cuts, windows or offsets
//     rows: only `dialog.lines` decides height, scrolling and field areas.
//   - A prompt keeps what it renders for a width and theme (a body, a
//     preview); `dialog.lines` only slices it, so a frame's cost does not
//     grow with the content.
//   - A prompt for a request closes only on that request's own `…Ended`
//     event, which `internal/app` sends once for every request. It never
//     closes on `TurnEnd` or `SessionChanged`.
//   - A dialog always draws both rules; do not add a dialog variant for what
//     surrounds it.
//   - A dialog's key hints are one row, the last above its bottom rule. Too
//     wide for one row, it breaks between hints, never inside one.
//   - A prompt lists its own hints as `hints`, the way out last, each
//     `<key> to <verb>`, from `binding` where a binding names the key (the
//     way out is `binding(km.dismiss, …)`). Every dialog names its way out.
//   - Only `dialog.lines` orders and joins hints: the scroll hint first,
//     while the body or pane is cut, then the hints, then the notice. Only
//     the dialog's host sets the scroll hint and the notice; a notice shown
//     while a dialog is open joins its hints.
//   - A `note` is text, never keys; only `hintRows` colours a hint.
//   - Dialog text with no colour of its own is drawn in the theme's `text`.
//   - A menu's argument candidates are a list the menu filters or, for a
//     command marked `Typed`, asked again from the controller on every change
//     and shown as given. While a `Typed` reply is pending, the keys that
//     pick a row wait for it and apply to its rows.
//   - A candidate ending in `/` is a step, filled in and not run, for `@` and
//     arguments alike.
//
// # Rows
//
//   - In a transcript row, a line's text starts `step` columns past the text
//     of the line it sits under: a `↳` line under its title, a body under the
//     last of the two. Only `outline` in `render.go` places a line and no
//     caller names a column.
//   - A tool's `Display` hands over text flush left and never a column. A
//     preview has a sign column only when it has added or removed lines.
//   - What a call shows in each state is decided once, in `callLine` and
//     `callBody` in `render.go`, for a row and a group member alike. A
//     running call is never expanded.
//   - A stretch of calls is a group from its second call once one has
//     succeeded. Its calls stay in start order, running ones included; a
//     group with a running call is never drawn closed; a call that did not
//     succeed is a row of its own.
//   - A call's arguments are drawn for a person, never as JSON: as labelled
//     lines, one per value, nested ones under their name and a multi-line
//     one behind a bar (`tool.ArgsPreview`), and in a row's title as
//     `name: value` pairs.
//   - An approval of a tool with no preview of its own is its label and
//     those lines. A string that would read as another value, or whose ends
//     would not show, is quoted.
//   - Only a name starts a row in `text` at a name's column, and no rule
//     reads a title to leave an argument out.
//   - A row's colour is a neutral or a signal: `text` for what the row is,
//     `muted` for content shown on request, for running and for a row's
//     output whatever its bullet's colour, `dim` for detail to skip, green
//     for success, yellow for a person or a rule saying no or cutting it
//     short, red for a failure that ran. No accent colour appears on a row.
//   - The `↳` line takes the bullet's colour only when the row did not
//     succeed.
//   - A row's text is its `spans`: the cells that hold text, each with how
//     it joins the row above and the table cell it is in. A row with none is
//     decoration, which is only what Kopi draws to frame text; whitespace
//     that belongs to the text is text.
//   - Only the function that places text in a row records its span.
//     Selection, its highlight and the copy read spans and never what a cell
//     holds.
//   - The table cell under a pointer is the drawn column it is in, from the
//     edge its span records, never the nearest text.
//   - A dialog's rows and the queue's carry spans as the transcript's do; a
//     row drawn as one string (the status line, an agent or workflow row,
//     the menu, the working row, the composer) is text as drawn. A preview
//     beside the options is a selection of its own.
//
// # Markdown
//
//   - Assistant markdown is parsed by goldmark and drawn in `markdown.go`:
//     one case per block kind in `block`, per inline kind in `inline`, per
//     language in `code`.
//   - Something new to draw is a new case, never a pass over the text before
//     parsing or over the rows after. A node with no case shows as written.
//   - `TestMarkdownProperties` holds every case to three properties: no row
//     wider than the width, no text of the reply dropped (a closed `mermaid`
//     block drawn as its diagram excepted), and a streamed reply ending as a
//     whole render does.
//   - `mermaid-ascii` draws a closed `mermaid` block in `code`; it shows as
//     code while open, when it is a flowchart or of another type, when the
//     library fails on it or when it is wider than the width.
//
// # Live state
//
//   - What a row shows of something still going (when a call began to run,
//     its output so far, that it waits and since when, when a retry is due)
//     arrives as a field of an event and lives in the transcript. The TUI
//     parses none of it out of result text and keeps no copy beside the
//     transcript.
//   - `Call.Clocked` in `internal/transcript` is the one test for a call
//     that depends on the clock. Such a call is drawn on every tick from its
//     fields and the time and is never cached; a settled call stays cached,
//     a settled member of the same group included.
//   - No tick compares against a time it remembered to decide whether to
//     read or draw; the workflow dialog's body cache per second is the one
//     exception.
//   - The spinner's tick only wakes the screen. Only `tick()`, run after
//     every `Update`, starts it, while `tickWanted()`.
//   - What would flash is held back for `hintDelay`: a key that acts on a
//     running command, the working row for an activity (a connection, a
//     login), a running call's time, its output and a waiting mark.
//   - A key is named only while it would act, and on the row of the command
//     it acts on: a Bash call's running line, a user command's block. The
//     working row names none.
//   - A running command's output in a row is cut twice: at its source to the
//     newest `maxOutputPart` bytes on rune boundaries, and on screen by
//     `tailRows` in `render.go`, to rows. `N earlier lines` counts the lines
//     that show no row. Nothing else cuts, counts or flags it.
//   - `bodyText` drops escape sequences, then keeps what follows a line's
//     last carriage return, then drops blank lines at the end of output,
//     before any row is drawn, opened or not; it reads nothing else of a
//     terminal.
//   - `wrap` in `render.go` returns no row wider than the width, a single
//     cell wider than the width excepted.
//   - A drag held in the transcript holds its lines: `relayout` does not
//     rebuild them until the drag ends, on release, a key press, the next
//     press or the terminal losing focus. No other code tests for a drag to
//     skip a redraw; the rows below the transcript are rebuilt as always.
package tui
