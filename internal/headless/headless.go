// Package headless is the one-shot frontend: it sends one prompt to the
// Controller and prints the final message of the reply, or with json the run
// as JSON lines.
package headless

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/event"
)

type Frontend struct {
	c      *app.Controller
	prompt string
	out    io.Writer
	// version is Kopi's, named on the init line; json selects the line output.
	version string
	json    bool
	// reply is the last turn's text, kept for the result line.
	reply string
}

// New returns a frontend for prompt, which must not be blank. With json it
// writes the run as JSON lines instead of the reply; version is Kopi's.
func New(c *app.Controller, prompt string, out io.Writer, json bool, version string) *Frontend {
	return &Frontend{c: c, prompt: prompt, out: out, json: json, version: version}
}

// Run sends the prompt and waits for its turn to end, then for the running
// subagents and workflows and the turns their ends wake, and finishes with the
// last turn's outcome; a turn that does not complete finishes the run at once.
// interrupts delivers SIGINT, which interrupts the running turn or, with only
// subagents and workflows left, ends the run.
//
// With json, a run whose session has opened ends with a result line whatever
// the outcome.
func (f *Frontend) Run(ctx context.Context, interrupts <-chan os.Signal) error {
	if !f.json {
		return f.run(ctx, interrupts)
	}
	started := time.Now()
	s := newStream(f.out)
	st := f.c.Status()
	s.push(initLine{Type: "init", KopiVersion: f.version, SessionID: st.SessionID, Model: st.Model, Mode: st.Mode.String()})
	unsubscribe := f.c.Subscribe(s.event)
	runErr := f.run(ctx, interrupts)
	unsubscribe()
	writeErr := s.stop()
	if runErr == nil {
		runErr = writeErr
	}
	if err := f.writeResult(s, runErr, time.Since(started)); runErr == nil {
		runErr = err
	}
	return runErr
}

// writeResult writes the result line for a run that ended with runErr. A
// cancelled context or SIGINT is an interrupted run, any other error a failed
// one.
func (f *Frontend) writeResult(s *stream, runErr error, elapsed time.Duration) error {
	line := resultLine{Type: "result", Status: event.Completed.String(), Result: f.reply, DurationMS: elapsed.Milliseconds()}
	if runErr != nil {
		line.Error = runErr.Error()
		line.Status = event.Failed.String()
		if errors.Is(runErr, ErrInterrupted) || errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
			line.Status = event.Interrupted.String()
		}
	}
	st := f.c.Status()
	line.Usage = usageLine{Input: st.Tokens.Input, Output: st.Tokens.Output, CacheRead: st.Tokens.CacheRead, CacheWrite: st.Tokens.CacheWrite}
	line.CostUSD = st.TotalCost
	if err := s.enc.Encode(line); err != nil {
		return fmt.Errorf("failed to write the stream: %w", err)
	}
	return nil
}

func (f *Frontend) run(ctx context.Context, interrupts <-chan os.Signal) error {
	turns := f.c.FollowWork()
	defer turns.Close()
	if _, err := f.c.Prompt(ctx, f.prompt); err != nil {
		return err
	}
	var last *app.Work
	for {
		w, live, changed := turns.Next()
		switch {
		case w != nil:
			if err := f.await(ctx, interrupts, w); err != nil {
				return err
			}
			if w.Outcome().Status != event.Completed {
				return f.finish(w.Outcome(), w.Reply())
			}
			last = w
		case !live:
			return f.finish(last.Outcome(), last.Reply())
		default:
			select {
			case <-ctx.Done():
				return fmt.Errorf("failed to finish the turn: %w", ctx.Err())
			case <-interrupts:
				return ErrInterrupted
			case <-changed:
			}
		}
	}
}

// await waits for w, interrupting it on SIGINT.
func (f *Frontend) await(ctx context.Context, interrupts <-chan os.Signal, w *app.Work) error {
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("failed to finish the turn: %w", ctx.Err())
		case <-interrupts:
			f.c.Interrupt(app.Main)
		case <-w.Done():
			return nil
		}
	}
}

func (f *Frontend) finish(outcome event.Outcome, text string) error {
	switch outcome.Status {
	case event.Failed:
		return fmt.Errorf("%w: %s", ErrFailed, outcome.Message)
	case event.Interrupted:
		return ErrInterrupted
	}
	if f.json {
		f.reply = text
		return nil
	}
	if text == "" {
		return nil
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	if _, err := io.WriteString(f.out, text); err != nil {
		return fmt.Errorf("failed to print the reply: %w", err)
	}
	return nil
}
