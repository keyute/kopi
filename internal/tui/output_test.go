package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShellOutputUsesExplicitForegroundAndThemeMuted(t *testing.T) {
	const raw = "muted \x1b[1;31;44mred \x1b[39mnormal \x1b[93mbright \x1b[0mnormal\n" +
		"\x1b[38;5;7mindexed \x1b[38;2;1;2;3mrgb \x1b[mnormal\n" +
		"\x9b38:5:213mindexed \x1b[38:2::4:5:6mrgb \x1b[;mnormal"
	for _, th := range []theme{mocha(), latte(), ansiTheme("native", "7", "8", "0")} {
		muted := fg(th.muted).Render
		assert.Equal(t, []string{
			muted("muted ") + "\x1b[31mred \x1b[m" + muted("normal ") + "\x1b[93mbright \x1b[m" + muted("normal"),
			"\x1b[38;5;7mindexed \x1b[m\x1b[38;2;1;2;3mrgb \x1b[m" + muted("normal"),
			"\x1b[38;5;213mindexed \x1b[m\x1b[38;2;4;5;6mrgb \x1b[m" + muted("normal"),
		}, texts(shellOutput(raw, true).body(60, th)))
	}
}

func TestShellOutputKeepsOnlyValidatedForeground(t *testing.T) {
	th := mocha()
	for name, sequence := range map[string]string{
		"other attributes":  "\x1b[1;2;3;4:3;5;7;8;9;41;101;22;49m",
		"background RGB":    "\x1b[48;2;0;31;39m",
		"underline index":   "\x1b[58;5;97m",
		"underline RGB":     "\x1b[58:2::31:39:0m",
		"OSC clipboard":     "\x1b]52;c;dGVzdA==\a",
		"OSC hyperlink":     "\x1b]8;;https://example.invalid/\x1b\\\x1b]8;;\x1b\\",
		"DCS":               "\x1bPpayload\x1b\\",
		"tmux OSC52":        "\x1bPtmux;\x1b\x1b]52;c;dGVzdA==\a\x1b\\",
		"APC":               "\x1b_payload\x1b\\",
		"cursor and erase":  "\x1b[2A\x1b[2J",
		"controls":          "\x00\a\b\v\f\x7f\u0085\u009b\x9c",
		"private CSI":       "\x1b[?32m",
		"index range":       "\x1b[38;5;256m\x1b[38;5;99999999999999999m",
		"RGB range":         "\x1b[38:2:1:256:3m\x1b[38;2;0;300;31m",
		"missing values":    "\x1b[38;5m\x1b[48;2;39;31m\x1b[38:2:1::3m",
		"other color space": "\x1b[38:2:3:1:2:3m",
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, []string{"\x1b[31mstill red\x1b[m"}, texts(shellOutput("\x1b[31mstill "+sequence+"red", true).body(60, th)))
		})
	}
	assert.Equal(t, []string{fg(th.muted).Render("before")}, texts(shellOutput("before\x1b[31", true).body(60, th)))
}

func TestShellOutputWithInterruptedCSIUsesPlainText(t *testing.T) {
	th := mocha()
	for _, tc := range []struct{ raw, want string }{
		{"\x1b[31\x00mred", "red"},
		{"\x1b[32mgreen\x9b\t31mred", "green    red"},
	} {
		for _, redraw := range []bool{false, true} {
			rows := shellOutput(tc.raw, redraw).body(60, th)
			assert.Equal(t, []string{fg(th.muted).Render(tc.want)}, texts(rows))
			s := selection{anchor: point{0, 0}, head: point{0, len(tc.want)}}
			assert.Equal(t, tc.want, s.text(rows))
		}
	}
}

func TestShellOutputWrapsAndCopiesPlainCRRedraws(t *testing.T) {
	const raw = "\x1b[32mold\rnew\r\x1b[0m\n\x1b[34m\t世界 well-known\n👩\x1b[93m\u200d💻ok\n\x1b[m \n"
	th := mocha()
	out := shellOutput(raw, true)
	assert.Equal(t, clean(bodyText(raw)), out.text)
	rows := out.body(10, th)
	plain := bodyLines(bodyText(raw), fg(th.muted), 10)
	require.Len(t, rows, len(plain))
	for i, r := range rows {
		assert.Equal(t, plain[i].spans, r.spans)
		assert.Equal(t, ansi.Strip(plain[i].text), ansi.Strip(r.text))
		assert.True(t, strings.HasSuffix(r.text, ansi.ResetStyle))
	}
	assert.Equal(t, "\x1b[32mnew\x1b[m", rows[0].text)
	assert.Equal(t, "\x1b[34m👩‍💻\x1b[m\x1b[93mok\x1b[m", rows[len(rows)-1].text)
	for _, drawn := range [][]line{shift(rows, 6), shift(plain, 6)} {
		last := len(drawn) - 1
		s := selection{anchor: point{0, 6}, head: point{last, drawn[last].spans[0].to}}
		assert.Equal(t, "new\n    世界 well-known\n👩‍💻ok", s.text(drawn))
	}
}

func TestShellOutputTailCarriesColourFromHiddenLinesAndWraps(t *testing.T) {
	const raw = "\x1b[36mstart\nnot shown\nabcdefghijklmnop\n\x1b[39mend\n \t\x1b[31m\r\n"
	th := mocha()
	rows := shellOutput(raw, true).tailRows(2, 12, th)
	assert.Equal(t, []string{"… 2 earlier", "lines", "mnop", "end"}, strings.Split(ansi.Strip(strings.Join(texts(rows), "\n")), "\n"))
	require.Len(t, rows, 4)
	assert.Equal(t, "\x1b[36mmnop\x1b[m", rows[2].text)
	assert.Equal(t, joinLine, rows[2].spans[0].join)
	assert.Equal(t, fg(th.muted).Render("end"), rows[3].text)
}
