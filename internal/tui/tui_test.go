package tui

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/event"
)

func TestNewQueuesEventsBeforeRun(t *testing.T) {
	c := &fakeController{}
	f := New(c, strings.NewReader(""), &bytes.Buffer{}, testOptions())
	require.NotNil(t, c.subscriber)

	c.subscriber(event.SessionChanged{SessionID: "s1"})
	c.subscriber(event.Notice{Text: "hi"})

	assert.Equal(t, eventsMsg{event.SessionChanged{SessionID: "s1"}, event.Notice{Text: "hi"}}, f.bridge.wait()())
}

type quitController struct {
	fakeController
	ctx chan context.Context
}

func (c *quitController) Submit(ctx context.Context, _, _ string, _ ...string) (*app.Work, error) {
	c.ctx <- ctx
	return nil, app.ErrQuit
}

func TestRunNormalQuitCancelsOwnedContext(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &quitController{ctx: make(chan context.Context, 1)}
	f := New(c, strings.NewReader("/quit\r"), &lockedBuffer{}, testOptions())
	done := make(chan error, 1)
	go func() { done <- f.Run(parent, nil) }()
	var owned context.Context
	select {
	case owned = <-c.ctx:
	case <-time.After(waitLimit):
		t.Fatal("quit was not submitted")
	}
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitLimit):
		t.Fatal("Run did not return")
	}
	assert.ErrorIs(t, owned.Err(), context.Canceled)
	assert.NoError(t, parent.Err())
}

func TestExitHint(t *testing.T) {
	assert.Empty(t, exitHint(app.Status{SessionID: "s1", Model: "anthropic/claude-sonnet-4-5"}))
	assert.Equal(t, "Resume with: kopi -r s1", exitHint(app.Status{SessionID: "s1", Model: "anthropic/claude-sonnet-4-5", MessageCount: 2}))
}

// waitLimit only guards against a hung test; no test relies on it elapsing.
const waitLimit = 30 * time.Second

// lockedBuffer is the program's output; the renderer writes from its own
// goroutine.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *lockedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// runFrontend runs a Frontend over in-memory input and output; the input is
// at EOF, which Bubble Tea treats as no more keys rather than an error.
func runFrontend(t *testing.T, c *fakeController, stop func(cancel context.CancelFunc, interrupts chan<- os.Signal)) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := &lockedBuffer{}
	f := New(c, strings.NewReader(""), out, testOptions())
	interrupts := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx, interrupts) }()

	stop(cancel, interrupts)

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitLimit):
		t.Fatal("Run did not return")
	}
	return out.String()
}

func TestRunReturnsOnContextCancel(t *testing.T) {
	out := runFrontend(t, &fakeController{}, func(cancel context.CancelFunc, _ chan<- os.Signal) { cancel() })
	assert.NotContains(t, out, "Resume with")
}

func TestRunQuitsOnSecondInterruptAtIdleAndPrintsResumeHint(t *testing.T) {
	c := &fakeController{status: app.Status{SessionID: "s1", Model: "anthropic/claude-sonnet-4-5", MessageCount: 1}}
	out := runFrontend(t, c, func(_ context.CancelFunc, interrupts chan<- os.Signal) {
		interrupts <- os.Interrupt
		interrupts <- os.Interrupt
	})
	assert.True(t, strings.HasSuffix(out, "Resume with: kopi -r s1\n"), "output ends %q", out[max(0, len(out)-100):])
}

// watchBuffer closes seen once the output holds want.
type watchBuffer struct {
	lockedBuffer
	want string
	seen chan struct{}
	once sync.Once
}

func (w *watchBuffer) Write(p []byte) (int, error) {
	n, err := w.lockedBuffer.Write(p)
	if strings.Contains(w.String(), w.want) {
		w.once.Do(func() { close(w.seen) })
	}
	return n, err
}

func TestRunReportsTheProgramStatusAndClearsItOnExit(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &fakeController{}
	out := &watchBuffer{want: "\x1b]7501;state=working", seen: make(chan struct{})}
	f := New(c, strings.NewReader(""), out, testOptions())
	c.subscriber(event.TurnStart{Prompt: "go"})
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx, nil) }()

	select {
	case <-out.seen:
	case <-time.After(waitLimit):
		t.Fatal("no working report")
	}
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitLimit):
		t.Fatal("Run did not return")
	}
	assert.True(t, strings.HasSuffix(out.String(), ansi.ClearProgramStatus+ansi.ResetModeLightDark), "output ends %q", out.String()[max(0, len(out.String())-60):])
}

func TestRunReportsTheResumeCommandAndKeepsItOnExit(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &fakeController{status: app.Status{SessionID: "s1", MessageCount: 1, Workspace: "/work/proj"}}
	out := &watchBuffer{want: "\x1b]7577;", seen: make(chan struct{})}
	opts := testOptions()
	opts.ResumeCommand, opts.ResumeToken = []string{"kopi"}, "aaaaaaaaaaaaaaaaaaaaaa"
	f := New(c, strings.NewReader(""), out, opts)
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx, nil) }()

	select {
	case <-out.seen:
	case <-time.After(waitLimit):
		t.Fatal("no resume report")
	}
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitLimit):
		t.Fatal("Run did not return")
	}
	assert.Contains(t, out.String(), "argv=")
	assert.NotContains(t, out.String(), "clear=1")
}
