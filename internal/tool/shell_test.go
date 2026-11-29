package tool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/sandbox"
)

var ErrTimedOut = errors.New("command timed out")

// Run returns the command's combined output. The error of a command that
// failed or timed out carries the output, then the reason on a final line.
func (s *Shell) Run(ctx context.Context, command string, timeout time.Duration) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if runCtx.Err() != nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("%s\n%w after %v", noOutputNotice, ErrTimedOut, timeout)
	}
	p, err := s.start(ctx, command)
	if err != nil {
		return "", err
	}
	select {
	case <-p.done:
	case <-runCtx.Done():
		reason := ctx.Err()
		if reason == nil {
			reason = fmt.Errorf("%w after %v", ErrTimedOut, timeout)
		}
		p.stop(reason)
		<-p.done
	}
	return p.result()
}

const testTimeout = time.Minute

func runShell(t *testing.T, sh *Shell, command string) (string, error) {
	t.Helper()
	return sh.Run(t.Context(), command, testTimeout)
}

func TestShellDoesNotStartCanceledRun(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "canceled"
		if deadline {
			name = "parent deadline"
		}
		t.Run(name, func(t *testing.T) {
			sh := NewShell(t.TempDir(), nil)
			// A Start attempt must fail differently from cancellation.
			sh.shell = filepath.Join(sh.dir, "missing-shell")
			var ctx context.Context
			var cancel context.CancelFunc
			if deadline {
				ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			} else {
				ctx, cancel = context.WithCancel(t.Context())
			}
			defer cancel()
			cancel()

			out, err := sh.Run(ctx, "echo unexpected", testTimeout)

			require.ErrorIs(t, err, ctx.Err())
			assert.Equal(t, ctx.Err().Error(), err.Error())
			assert.Empty(t, out)
		})
	}
}

func TestShellDoesNotStartExpiredRun(t *testing.T) {
	sh := NewShell(t.TempDir(), nil)
	sh.shell = filepath.Join(sh.dir, "missing-shell")

	out, err := sh.Run(t.Context(), "echo unexpected", -time.Second)

	require.ErrorIs(t, err, ErrTimedOut)
	assert.Equal(t, fmt.Sprintf("%s\n%s after -1s", noOutputNotice, ErrTimedOut), err.Error())
	assert.Empty(t, out)
}

func TestShellCombinesOutputInOrder(t *testing.T) {
	sh := NewShell(t.TempDir(), nil)

	out, err := runShell(t, sh, "echo out; echo err >&2; echo out2")

	require.NoError(t, err)
	assert.Equal(t, "out\nerr\nout2\n", out)
}

func TestShellKeepsHeadAndTailOfLongOutput(t *testing.T) {
	sh := NewShell(t.TempDir(), nil)

	// 1000 lines of 100 bytes.
	out, err := runShell(t, sh, `i=0; while [ $i -lt 1000 ]; do printf '%099d\n' $i; i=$((i+1)); done`)

	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, fmt.Sprintf("%099d\n", 0)))
	assert.True(t, strings.HasSuffix(out, fmt.Sprintf("%099d\n", 999)))
	assert.Contains(t, out, "\n[… 70000 bytes cut …]\n")
	assert.Len(t, out, 2*maxOutputPart+len("\n[… 70000 bytes cut …]\n"))
}

func TestOutputBufferStaysBounded(t *testing.T) {
	var b outputBuffer
	chunk := []byte(strings.Repeat("x", 4099))
	for b.total < 10<<20 {
		_, err := b.Write(chunk)
		require.NoError(t, err)
		require.LessOrEqual(t, len(b.head), maxOutputPart)
		require.LessOrEqual(t, len(b.tail), maxOutputPart)
		require.LessOrEqual(t, cap(b.tail), 2*maxOutputPart)
	}
	_, err := b.Write([]byte(strings.Repeat("y", 64<<10)))
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("y", maxOutputPart), string(b.tail))
	assert.LessOrEqual(t, cap(b.tail), 2*maxOutputPart)
}

func TestShellReportsExitStatus(t *testing.T) {
	sh := NewShell(t.TempDir(), nil)

	_, err := runShell(t, sh, "echo oops; exit 3")

	require.ErrorIs(t, err, ErrExitStatus)
	assert.True(t, strings.HasPrefix(err.Error(), "oops\n"))
	assert.True(t, strings.HasSuffix(err.Error(), "exit code 3"))
}

func TestShellStartsFreshEachCall(t *testing.T) {
	dir := t.TempDir()
	sh := NewShell(dir, nil)

	_, err := runShell(t, sh, "cd /; export KOPI_SHELL_TEST_X=1")
	require.NoError(t, err)
	out, err := runShell(t, sh, `pwd; echo "x=$KOPI_SHELL_TEST_X"`)

	require.NoError(t, err)
	assert.Equal(t, dir+"\nx=\n", out)
}

func TestShellHasNoInput(t *testing.T) {
	sh := NewShell(t.TempDir(), nil)

	out, err := runShell(t, sh, "cat")

	require.NoError(t, err)
	assert.Equal(t, noOutputNotice, out)
}

func TestShellFallsBackToSh(t *testing.T) {
	t.Setenv("PATH", "")

	sh := NewShell(t.TempDir(), nil)

	assert.Equal(t, "/bin/sh", sh.shell)
	out, err := runShell(t, sh, "echo hi")
	require.NoError(t, err)
	assert.Equal(t, "hi\n", out)
}

func TestShellReportsNoOutput(t *testing.T) {
	sh := NewShell(t.TempDir(), nil)

	out, err := runShell(t, sh, "true")

	require.NoError(t, err)
	assert.Equal(t, noOutputNotice, out)
}

func TestOutputBufferReadsWhileWritten(t *testing.T) {
	var b outputBuffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 1000 {
			_, _ = b.Write([]byte("x"))
		}
	}()
	for {
		select {
		case <-done:
			assert.Equal(t, strings.Repeat("x", 1000), b.String())
			return
		default:
			_ = b.String()
		}
	}
}

func TestOutputBufferRecent(t *testing.T) {
	const text = "aé日本語😀z "
	for _, total := range []int{200, maxOutputPart - 1, maxOutputPart, 2*maxOutputPart + 10} {
		for _, chunk := range []int{3, 7, 4999} {
			t.Run(fmt.Sprintf("%d bytes in %d", total, chunk), func(t *testing.T) {
				written := strings.Repeat(text, total/len(text)+1)[:total]
				var b outputBuffer
				assert.Empty(t, b.recent())
				for start := 0; start < total; start += chunk {
					end := min(start+chunk, total)
					_, _ = b.Write([]byte(written[start:end]))
					got := b.recent()
					require.True(t, utf8.ValidString(got))
					require.NotContains(t, got, "�")
					require.LessOrEqual(t, len(got), maxOutputPart)
					require.True(t, slices.ContainsFunc([]int{0, 1, 2, 3}, func(k int) bool {
						return end-k >= 0 && strings.HasSuffix(written[:end-k], got)
					}), "recent is not the newest output at %d bytes", end)
				}
			})
		}
	}
}

func TestOutputBufferRecentKeepsAnInvalidLeadingByteOfUncutOutput(t *testing.T) {
	var b outputBuffer
	_, _ = b.Write([]byte("\x80abc"))

	assert.Equal(t, "�abc", b.recent())
}

func TestOutputBufferRecentCutBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, boundary, want string
	}{
		{"malformed", "a\x80\x80\x80", "�"},
		{"valid", "😀", ""},
		{"replacement rune", "�x", "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b outputBuffer
			_, _ = b.Write([]byte(strings.Repeat("x", 2*maxOutputPart)))
			_, _ = b.Write([]byte(tc.boundary))
			_, _ = b.Write([]byte(strings.Repeat("a", maxOutputPart-3)))

			assert.Equal(t, tc.want+strings.Repeat("a", maxOutputPart-3), b.recent())
		})
	}
}

func TestOutputBufferRecentSettledIncompleteRune(t *testing.T) {
	var b outputBuffer
	_, _ = b.Write([]byte("\xe2"))
	assert.Empty(t, b.recent())

	b.close()
	assert.Equal(t, "�", b.recent())
}

func TestOutputBufferRecentCapsRepairedOutput(t *testing.T) {
	var b outputBuffer
	_, _ = b.Write([]byte(strings.Repeat("a\xff", maxOutputPart/2)))

	got := b.recent()
	want := strings.Repeat("a�", maxOutputPart/2)
	assert.True(t, utf8.ValidString(got))
	assert.LessOrEqual(t, len(got), maxOutputPart)
	assert.True(t, strings.HasSuffix(want, got))
	assert.Greater(t, len(got), maxOutputPart-utf8.UTFMax)
}

func TestShellCanceledResultUsesReceivedBytes(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want string
	}{
		{"empty", "", "context canceled"},
		{"incomplete rune", "\xe2", "�\ncontext canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b outputBuffer
			_, _ = b.Write([]byte(tc.data))
			b.close()
			p := process{out: &b, reason: context.Canceled}

			out, err := p.result()
			assert.Empty(t, out)
			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, tc.want, err.Error())
		})
	}
}

func TestOutputBufferFollowReportsChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b outputBuffer
		got := make(chan string, 8)
		stop := b.follow(func(s string) { got <- s })

		time.Sleep(2 * outputEvery)
		assert.Empty(t, got, "nothing before the first byte")

		_, _ = b.Write([]byte("a"))
		time.Sleep(outputEvery)
		assert.Equal(t, "a", <-got)

		time.Sleep(2 * outputEvery)
		assert.Empty(t, got, "nothing when nothing changed")

		_, _ = b.Write([]byte("b"))
		time.Sleep(outputEvery)
		assert.Equal(t, "ab", <-got)

		stop()
		_, _ = b.Write([]byte("c"))
		time.Sleep(2 * outputEvery)
		assert.Empty(t, got, "nothing after stop")
	})
}

func TestOutputBufferFollowsNothingWithoutOutput(t *testing.T) {
	var b outputBuffer

	assert.NotPanics(t, b.follow(nil))
}

func TestRefusedNote(t *testing.T) {
	assert.Empty(t, refusedNote(nil))
	assert.Equal(t, "\n[sandbox refused network access to: a.test:443]\n", refusedNote([]string{"a.test:443"}))
	assert.Equal(t, "\n[sandbox refused network access to: a.test:443, b.test:80]\n", refusedNote([]string{"a.test:443", "b.test:80"}))
}

func TestShellFiltersNetwork(t *testing.T) {
	assert.False(t, NewShell(t.TempDir(), nil).FiltersNetwork())
	assert.False(t, NewShell(t.TempDir(), &sandbox.Sandbox{}).FiltersNetwork())
}

func newSavedOutputs(t *testing.T) (*Outputs, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "outputs")
	o := NewOutputs(dir)
	require.NoError(t, o.Select("s1"))
	return o, filepath.Join(dir, "s1")
}

func TestShellSavesLongOutputToAFile(t *testing.T) {
	outputs, dir := newSavedOutputs(t)
	sh := NewShell(t.TempDir(), nil).WithOutputs(outputs)

	out, err := runShell(t, sh, "seq 1 20000")

	require.NoError(t, err)
	files, err := filepath.Glob(filepath.Join(dir, "*.txt"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	data, err := os.ReadFile(files[0])
	require.NoError(t, err)
	var want strings.Builder
	for i := 1; i <= 20000; i++ {
		fmt.Fprintf(&want, "%d\n", i)
	}
	assert.Equal(t, want.String(), string(data))
	assert.Contains(t, out, "full output: "+files[0]+"; use Read with offset=")
}

func TestShellSavesNothingForShortOutput(t *testing.T) {
	outputs, dir := newSavedOutputs(t)
	sh := NewShell(t.TempDir(), nil).WithOutputs(outputs)

	out, err := runShell(t, sh, "seq 1 100")

	require.NoError(t, err)
	assert.NotContains(t, out, "cut")
	assert.NoDirExists(t, dir)
}
