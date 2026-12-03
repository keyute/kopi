package policy

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCommandPatternForms(t *testing.T) {
	for _, tc := range []struct {
		pattern     string
		match, miss []string
	}{
		{"git status", []string{"git status"}, []string{"git status -s", "git statusx", "Git status", "git  status x"}},
		{"git status *", []string{"git status", "git status --short", "git status a b"}, []string{"git statusx", "git"}},
		{"git*", []string{"git", "git status", "gitk"}, []string{"xgit"}},
		{"git * --force", []string{"git push --force", "git push origin --force"}, []string{"git push"}},
		{"  git   status  ", []string{"git status"}, []string{"git status -s"}},
		{"*", []string{"anything at all", "a\nb"}, nil},
		{"ls [a-z]", []string{"ls [a-z]"}, []string{"ls a"}},
		{"echo (a|b).c", []string{"echo (a|b).c"}, []string{"echo a", "echo axc"}},
	} {
		p := compileCommand(tc.pattern)
		for _, c := range tc.match {
			assert.True(t, p.re.MatchString(c), "%q should match %q", tc.pattern, c)
		}
		for _, c := range tc.miss {
			assert.False(t, p.re.MatchString(c), "%q should not match %q", tc.pattern, c)
		}
	}
}

func TestParseScriptSimpleCommands(t *testing.T) {
	for _, tc := range []struct {
		command string
		simple  []string
	}{
		{"git status", []string{"git status"}},
		{"  git   status  ", []string{"git status"}},
		{`git commit -m "a  b" 'c'`, []string{`git commit -m "a  b" c`}},
		{"a && b || c | d", []string{"a", "b", "c", "d"}},
		{"a; b\nc", []string{"a", "b", "c"}},
		{"a # b && c", []string{"a"}},
		{`r\m "a\"b" 'c d'`, []string{`rm a"b 'c d'`}},
		{`"r"m x`, []string{"rm x"}},
		{"ls *.go ~/x {a,b}", []string{"ls *.go ~/x {a,b}"}},
	} {
		assert.Equal(t, tc.simple, parseScript(tc.command).simple, tc.command)
	}
}

func TestParseScriptRefusesWhatAnAllowCannotJudge(t *testing.T) {
	for _, command := range []string{
		"go test $(go list ./...)",
		"go test `go list`",
		"go test > out",
		"go test 2>&1",
		"go test < in",
		"cat <<EOF\nx\nEOF",
		"FOO=1 go test",
		"FOO=1",
		"(go test)",
		"{ go test; }",
		"go test &",
		"coproc go test",
		"! go test",
		"go test |& tee",
		"go test $HOME",
		`go test "$HOME"`,
		`go test "$(x)"`,
		"go test $'a\\nb'",
		"export PATH=x",
		"let a=1",
		"go test <(x)",
		"if true; then go test; fi",
		"for i in a; do go test; done",
		"f() { go test; }",
		"go test; (rm x)",
		"go test &&",
		"",
		"# nothing",
	} {
		assert.Empty(t, parseScript(command).simple, command)
	}
}

func TestParseScriptListsEverySimpleCommandForDenyAndAsk(t *testing.T) {
	assert.Equal(t,
		[]string{"echo $(rm -rf x)", "rm -rf x", "git status", "ls"},
		parseScript("echo $(rm -rf x) && (git status; ls) > f").all)
	assert.Equal(t, []string{"rm -rf x"}, parseScript("FOO=1 rm -rf x").all)
	assert.Equal(t, []string{`rm "$x"`}, parseScript(`rm "$x"`).all)
}

func TestParseScriptFallsBackToRawTextOnParseError(t *testing.T) {
	s := parseScript("git   push && (")
	assert.Equal(t, "git push && (", s.raw)
	assert.Empty(t, s.all)
	assert.Empty(t, s.simple)

	p := compileCommand("git push *")
	assert.True(t, p.tightens(s))
	assert.False(t, p.loosens(s))
}

func TestCommandPatternTightensOnRawTextOrAnyCommand(t *testing.T) {
	for _, tc := range []struct {
		pattern, command string
		want             bool
	}{
		{"rm *", "rm x", true},
		{"rm *", "ls && rm x", true},
		{"rm *", "echo $(rm x)", true},
		{"rm *", "(ls; rm x)", true},
		{"rm *", "FOO=1 rm x", true},
		{"rm *", "if true; then rm x; fi", true},
		{"rm *", "echo 'rm x'", false},
		{"rm *", `r\m -rf x`, true},
		{"git push *", `git pu\sh origin`, true},
		{"rm *", `"r"m x`, true},
		{"export *", "true; export PATH=x", true},
		{"let *", "true; let a=1", true},
		{"declare *", "f() { declare -x a=b; }", true},
		{"rm *", `"rm" x`, true},
		{"rm *", "ls", false},
		{"rm *", "/bin/rm x", false},
		{"git push", "git push", true},
		{"git push", "git push origin", false},
	} {
		p := compileCommand(tc.pattern)
		assert.Equal(t, tc.want, p.tightens(parseScript(tc.command)), "%s vs %s", tc.pattern, tc.command)
	}
}

func TestCommandPatternLoosensOnlyWhenEverySimpleCommandMatches(t *testing.T) {
	p := compileCommand("git status *")
	assert.True(t, p.loosens(parseScript("git status")))
	assert.True(t, p.loosens(parseScript("git status && git status -s | git status")))
	assert.False(t, p.loosens(parseScript("git status && rm x")))
	assert.False(t, p.loosens(parseScript("git status > f")))
	assert.False(t, p.loosens(parseScript("git status $(x)")))
	assert.False(t, p.loosens(parseScript("")))
	assert.False(t, p.loosens(parseScript("'git status /x'")))
	assert.True(t, compileCommand("git commit *").loosens(parseScript(`git commit -m "fix bug"`)))
}
