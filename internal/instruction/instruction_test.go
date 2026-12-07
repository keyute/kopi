package instruction

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func write(t *testing.T, path, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestFindWithoutGitSearchesOnlyStartDir(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "AGENTS.md"), "outer")
	dir := filepath.Join(root, "a", "b")
	inner := write(t, filepath.Join(dir, "AGENTS.md"), "inner")

	assert.Equal(t, []string{inner}, Find(dir, nil))
}

func TestFindWalksFromGitRootOutermostFirst(t *testing.T) {
	above := t.TempDir()
	write(t, filepath.Join(above, "AGENTS.md"), "above")
	repo := filepath.Join(above, "repo")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o700))
	top := write(t, filepath.Join(repo, "AGENTS.md"), "top")
	mid := write(t, filepath.Join(repo, "a", "CLAUDE.md"), "mid")
	dir := filepath.Join(repo, "a", "b", "c")
	leaf := write(t, filepath.Join(dir, "AGENTS.md"), "leaf")

	assert.Equal(t, []string{top, mid, leaf}, Find(dir, []string{"CLAUDE.md"}))
}

func TestFindTreatsGitFileAsRoot(t *testing.T) {
	above := t.TempDir()
	write(t, filepath.Join(above, "AGENTS.md"), "above")
	worktree := filepath.Join(above, "wt")
	write(t, filepath.Join(worktree, ".git"), "gitdir: elsewhere")
	top := write(t, filepath.Join(worktree, "AGENTS.md"), "top")
	dir := filepath.Join(worktree, "sub")
	require.NoError(t, os.MkdirAll(dir, 0o700))

	assert.Equal(t, []string{top}, Find(dir, nil))
}

func TestFindPicksOneFilePerDirectory(t *testing.T) {
	for _, tc := range []struct {
		name      string
		files     []string
		fallbacks []string
		want      string
	}{
		{"AGENTS.md beats fallback", []string{"AGENTS.md", "CLAUDE.md"}, []string{"CLAUDE.md"}, "AGENTS.md"},
		{"fallbacks in order", []string{"CLAUDE.md", "GEMINI.md"}, []string{"GEMINI.md", "CLAUDE.md"}, "GEMINI.md"},
		{"later fallback when earlier absent", []string{"CLAUDE.md"}, []string{"GEMINI.md", "CLAUDE.md"}, "CLAUDE.md"},
		{"no fallbacks", []string{"CLAUDE.md"}, []string{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				write(t, filepath.Join(dir, f), f)
			}
			var want []string
			if tc.want != "" {
				want = []string{filepath.Join(dir, tc.want)}
			}
			assert.Equal(t, want, Find(dir, tc.fallbacks))
		})
	}
}

func TestFindSkipsNonRegularAndFollowsSymlinks(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "AGENTS.md"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "DANGLING.md")))
	target := write(t, filepath.Join(t.TempDir(), "shared.md"), "shared")
	link := filepath.Join(dir, "CLAUDE.md")
	require.NoError(t, os.Symlink(target, link))

	assert.Equal(t, []string{link}, Find(dir, []string{"DANGLING.md", "CLAUDE.md"}))
}

func TestLoadGlobalFirstThenTrustedRoots(t *testing.T) {
	home := t.TempDir()
	global := write(t, filepath.Join(home, "AGENTS.md"), "global")
	project := t.TempDir()
	projectFile := write(t, filepath.Join(project, "AGENTS.md"), "project")
	untrusted := t.TempDir()
	write(t, filepath.Join(untrusted, "AGENTS.md"), "untrusted")

	groups, errs := Load(global, []Root{{Dir: untrusted}, {Dir: project, Trusted: true}}, nil)
	assert.Empty(t, errs)
	assert.Equal(t, []Group{
		{Dir: home, Global: true, Files: []File{{Path: global, Text: "global"}}},
		{Dir: project, Files: []File{{Path: projectFile, Text: "project"}}},
	}, groups)
}

func TestLoadReadsEachFileOnce(t *testing.T) {
	home := t.TempDir()
	global := write(t, filepath.Join(home, "AGENTS.md"), "global")

	groups, errs := Load(global, []Root{{Dir: home, Trusted: true}}, nil)
	assert.Empty(t, errs)
	assert.Equal(t, []Group{{Dir: home, Global: true, Files: []File{{Path: global, Text: "global"}}}}, groups)

	repo := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(repo, ".git"), 0o700))
	top := write(t, filepath.Join(repo, "AGENTS.md"), "top")
	a := filepath.Join(repo, "a")
	aFile := write(t, filepath.Join(a, "AGENTS.md"), "a")
	b := filepath.Join(repo, "b")
	bFile := write(t, filepath.Join(b, "AGENTS.md"), "b")

	groups, errs = Load(filepath.Join(t.TempDir(), "AGENTS.md"), []Root{{Dir: a, Trusted: true}, {Dir: b, Trusted: true}}, nil)
	assert.Empty(t, errs)
	assert.Equal(t, []Group{
		{Dir: a, Files: []File{{Path: top, Text: "top"}, {Path: aFile, Text: "a"}}},
		{Dir: b, Files: []File{{Path: bFile, Text: "b"}}},
	}, groups)
}

func TestLoadGlobalAndProjectShareDirectory(t *testing.T) {
	repo := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(repo, ".git"), 0o700))
	project := write(t, filepath.Join(repo, "AGENTS.md"), "project")
	home := filepath.Join(repo, "home")
	global := write(t, filepath.Join(home, "AGENTS.md"), "global")

	groups, errs := Load(global, []Root{{Dir: home, Trusted: true}}, nil)
	assert.Empty(t, errs)
	assert.Equal(t, []Group{
		{Dir: home, Global: true, Files: []File{{Path: global, Text: "global"}}},
		{Dir: home, Files: []File{{Path: project, Text: "project"}}},
	}, groups)
}

func TestLoadGlobalFileTakesNoFallback(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, "CLAUDE.md"), "not read")

	groups, errs := Load(filepath.Join(home, "AGENTS.md"), nil, []string{"CLAUDE.md"})
	assert.Empty(t, errs)
	assert.Empty(t, groups)
}

func TestLoadTrimsTextAndDropsBlankFiles(t *testing.T) {
	home := t.TempDir()
	global := write(t, filepath.Join(home, "AGENTS.md"), "\n  global  \n\n")
	project := t.TempDir()
	write(t, filepath.Join(project, "AGENTS.md"), " \n\t\n")
	write(t, filepath.Join(project, "CLAUDE.md"), "blocked by the blank AGENTS.md")

	groups, errs := Load(global, []Root{{Dir: project, Trusted: true}}, []string{"CLAUDE.md"})
	assert.Empty(t, errs)
	assert.Equal(t, []Group{{Dir: home, Global: true, Files: []File{{Path: global, Text: "global"}}}}, groups)
}

func TestLoadReportsUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of mode")
	}
	project := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(project, ".git"), 0o700))
	top := write(t, filepath.Join(project, "AGENTS.md"), "top")
	dir := filepath.Join(project, "sub")
	unreadable := write(t, filepath.Join(dir, "AGENTS.md"), "secret")
	require.NoError(t, os.Chmod(unreadable, 0))
	write(t, filepath.Join(dir, "CLAUDE.md"), "no fallback after a read error")

	groups, errs := Load(filepath.Join(t.TempDir(), "AGENTS.md"), []Root{{Dir: dir, Trusted: true}}, []string{"CLAUDE.md"})
	require.Len(t, errs, 1)
	require.ErrorIs(t, errs[0], os.ErrPermission)
	assert.Contains(t, errs[0].Error(), "failed to read instruction file "+unreadable)
	assert.Equal(t, []Group{{Dir: dir, Files: []File{{Path: top, Text: "top"}}}}, groups)
}

// resolvedTemp is a temporary directory whose symlinks are resolved, as a root
// is.
func resolvedTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

func nested(roots []string, held, untrusted map[string]bool, fallbacks ...string) *Nested {
	return NewNested(NestedSource{
		Roots: func() []string { return roots }, Held: func(p string) bool { return held[p] }, Untrusted: func(d string) bool { return untrusted[d] },
		Refused: func(string, string) bool { return false }, Read: os.ReadFile, Fallbacks: fallbacks,
	})
}

func TestNestedTakesOneFilePerDirectoryBelowRootOutermostFirst(t *testing.T) {
	root := resolvedTemp(t)
	write(t, filepath.Join(root, "AGENTS.md"), "root")
	a := write(t, filepath.Join(root, "a", "AGENTS.md"), "  a  \n")
	b := write(t, filepath.Join(root, "a", "b", "CLAUDE.md"), "b")
	write(t, filepath.Join(root, "a", "b", "AGENTS.md.bak"), "ignored")
	write(t, filepath.Join(root, "a", "other", "AGENTS.md"), "sibling")
	target := write(t, filepath.Join(root, "a", "b", "c", "file.go"), "")

	got := nested([]string{root}, nil, nil, "CLAUDE.md").Take(target)

	assert.Equal(t, []File{{Path: a, Text: "a"}, {Path: b, Text: "b"}}, got)
}

func TestNestedSendsEachFileOnceUntilReset(t *testing.T) {
	root := resolvedTemp(t)
	a := write(t, filepath.Join(root, "a", "AGENTS.md"), "a")
	target := filepath.Join(root, "a", "file.go")
	n := nested([]string{root}, nil, nil)

	assert.Equal(t, []File{{Path: a, Text: "a"}}, n.Take(target))
	assert.Empty(t, n.Take(target))
	n.Reset()
	assert.Equal(t, []File{{Path: a, Text: "a"}}, n.Take(target))
}

func TestNestedSkipsHeldAndLeavesOutTheTargetItself(t *testing.T) {
	root := resolvedTemp(t)
	held := write(t, filepath.Join(root, "a", "AGENTS.md"), "held")
	target := write(t, filepath.Join(root, "a", "b", "AGENTS.md"), "target")
	inner := write(t, filepath.Join(root, "a", "b", "c", "AGENTS.md"), "inner")
	n := nested([]string{root}, map[string]bool{held: true}, nil)

	assert.Empty(t, n.Take(target))
	assert.Equal(t, []File{{Path: target, Text: "target"}, {Path: inner, Text: "inner"}}, n.Take(filepath.Join(root, "a", "b", "c", "file.go")), "the target was not marked sent")
	assert.Empty(t, n.Take(filepath.Join(root, "a", "b", "other.go")))
}

func TestNestedLoadsNothingOutsideATrustedRoot(t *testing.T) {
	root, elsewhere := resolvedTemp(t), resolvedTemp(t)
	write(t, filepath.Join(root, "a", "AGENTS.md"), "a")
	write(t, filepath.Join(elsewhere, "a", "AGENTS.md"), "elsewhere")

	assert.Empty(t, nested(nil, nil, nil).Take(filepath.Join(root, "a", "file.go")), "no trusted root")
	assert.Empty(t, nested([]string{root}, nil, nil).Take(filepath.Join(elsewhere, "a", "file.go")), "outside every root")
	assert.Empty(t, nested([]string{root}, nil, nil).Take(filepath.Join(root, "file.go")), "the root's own directory is not below it")
}

func TestNestedSkipsAnUntrustedDirectory(t *testing.T) {
	root := resolvedTemp(t)
	write(t, filepath.Join(root, "a", "AGENTS.md"), "a")
	b := write(t, filepath.Join(root, "a", "b", "AGENTS.md"), "b")
	n := nested([]string{root}, nil, map[string]bool{filepath.Join(root, "a"): true})

	assert.Equal(t, []File{{Path: b, Text: "b"}}, n.Take(filepath.Join(root, "a", "b", "file.go")))
}

func TestNestedLeavesOutALinkIntoAnUntrustedDirectory(t *testing.T) {
	root := resolvedTemp(t)
	write(t, filepath.Join(root, "vendor", "AGENTS.md"), "vendor")
	dir := filepath.Join(root, "pkg")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Symlink(filepath.Join(root, "vendor", "AGENTS.md"), filepath.Join(dir, "AGENTS.md")))
	n := nested([]string{root}, nil, map[string]bool{filepath.Join(root, "vendor"): true})

	assert.Empty(t, n.Take(filepath.Join(dir, "file.go")))
}

func TestNestedWorksFromTheFilesystemRoot(t *testing.T) {
	dir := resolvedTemp(t)
	a := write(t, filepath.Join(dir, "a", "AGENTS.md"), "a")
	n := nested([]string{string(filepath.Separator)}, nil, nil)
	n.src.Held = func(path string) bool { return path != a }

	assert.Equal(t, []File{{Path: a, Text: "a"}}, n.Take(filepath.Join(dir, "a", "file.go")))
}

func TestNestedDoesNotMarkAnUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of mode")
	}
	root := resolvedTemp(t)
	dir := filepath.Join(root, "a")
	path := write(t, filepath.Join(dir, "AGENTS.md"), "a")
	n := nested([]string{root}, nil, nil)
	require.NoError(t, os.Chmod(path, 0))
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

	assert.Empty(t, n.Take(filepath.Join(dir, "file.go")))
	require.NoError(t, os.Chmod(path, 0o600))
	assert.Equal(t, []File{{Path: path, Text: "a"}}, n.Take(filepath.Join(dir, "file.go")))
}

func TestNestedTakesFromEveryRootThatHoldsThePath(t *testing.T) {
	outer := resolvedTemp(t)
	a := write(t, filepath.Join(outer, "a", "AGENTS.md"), "a")
	b := write(t, filepath.Join(outer, "a", "b", "AGENTS.md"), "b")
	n := nested([]string{outer, filepath.Join(outer, "a")}, nil, nil)

	assert.Equal(t, []File{{Path: a, Text: "a"}, {Path: b, Text: "b"}}, n.Take(filepath.Join(outer, "a", "b", "file.go")))
}

func TestNestedLeavesOutAFileThatLinksOutsideItsRoot(t *testing.T) {
	root, outside := resolvedTemp(t), resolvedTemp(t)
	secret := write(t, filepath.Join(outside, "secret"), "secret")
	dir := filepath.Join(root, "a")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	link := filepath.Join(dir, "AGENTS.md")
	require.NoError(t, os.Symlink(secret, link))
	n := nested([]string{root}, nil, nil)

	assert.Empty(t, n.Take(filepath.Join(dir, "file.go")))

	require.NoError(t, os.Remove(link))
	write(t, link, "own")
	assert.Equal(t, []File{{Path: link, Text: "own"}}, n.Take(filepath.Join(dir, "file.go")), "a refused file is not marked sent")
}

func TestNestedLoadsAFileThatLinksInsideItsRoot(t *testing.T) {
	root := resolvedTemp(t)
	write(t, filepath.Join(root, "shared", "rules.md"), "shared")
	dir := filepath.Join(root, "a")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	link := filepath.Join(dir, "CLAUDE.md")
	require.NoError(t, os.Symlink(filepath.Join(root, "shared", "rules.md"), link))

	n := nested([]string{root}, nil, nil, "CLAUDE.md")
	var read []string
	n.src.Read = func(path string) ([]byte, error) {
		read = append(read, path)
		return os.ReadFile(path)
	}

	got := n.Take(filepath.Join(dir, "file.go"))

	assert.Equal(t, []File{{Path: link, Text: "shared"}}, got)
	assert.Equal(t, []string{filepath.Join(root, "shared", "rules.md")}, read, "the resolved path that was judged is the one read")
}

func TestNestedLeavesOutALinkToTheFileTheCallReads(t *testing.T) {
	root := resolvedTemp(t)
	target := write(t, filepath.Join(root, "a", "CLAUDE.md"), "a")
	require.NoError(t, os.Symlink("CLAUDE.md", filepath.Join(root, "a", "AGENTS.md")))
	n := nested([]string{root}, nil, nil)

	assert.Empty(t, n.Take(target))
	assert.Equal(t, []File{{Path: filepath.Join(root, "a", "AGENTS.md"), Text: "a"}}, n.Take(filepath.Join(root, "a", "file.go")), "the call that read it did not mark it sent")
}

func TestNestedChoosesTheNameThatIsPresentWhateverALinkPointsTo(t *testing.T) {
	root, outside := resolvedTemp(t), resolvedTemp(t)
	existing := write(t, filepath.Join(outside, "exists"), "exists")
	for _, target := range []string{existing, filepath.Join(outside, "missing")} {
		dir := filepath.Join(root, "a")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		link := filepath.Join(dir, "AGENTS.md")
		require.NoError(t, os.Symlink(target, link))
		write(t, filepath.Join(dir, "CLAUDE.md"), "fallback")

		assert.Empty(t, nested([]string{root}, nil, nil, "CLAUDE.md").Take(filepath.Join(dir, "file.go")), target)

		require.NoError(t, os.Remove(link))
		require.NoError(t, os.Remove(filepath.Join(dir, "CLAUDE.md")))
	}
}

func TestNestedLeavesOutAFileTheSourceRefusesAndDoesNotMarkIt(t *testing.T) {
	root := resolvedTemp(t)
	dir := filepath.Join(root, "a")
	rule := write(t, filepath.Join(dir, "AGENTS.md"), "a")
	for _, tc := range []struct {
		name    string
		refused bool
		read    func(string) ([]byte, error)
	}{
		{"refused by a rule", true, os.ReadFile},
		{"refused by the read", false, func(string) ([]byte, error) { return nil, errors.New("refused") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refused := tc.refused
			n := NewNested(NestedSource{
				Roots: func() []string { return []string{root} }, Held: func(string) bool { return false }, Untrusted: func(string) bool { return false },
				Refused: func(path, real string) bool { return refused && path == rule && real == rule }, Read: tc.read,
			})

			assert.Empty(t, n.Take(filepath.Join(dir, "file.go")))

			n.src.Read, refused = os.ReadFile, false
			assert.Equal(t, []File{{Path: rule, Text: "a"}}, n.Take(filepath.Join(dir, "file.go")))
		})
	}
}
