package tool

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/policy"
)

// addedDir adds a new directory to ws and returns it.
func addedDir(t *testing.T, ws *Workspace) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, ws.Add(Dir{Given: dir, Real: realPath(t, dir)}))
	return dir
}

func TestAddedDirectoryIsReachedThroughItsView(t *testing.T) {
	ws := newWorkspace(t, t.TempDir(), nil)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "hello")
	path := filepath.Join(dir, "a.txt")

	_, err := ws.in(path).Open(path)
	require.ErrorIs(t, err, ErrOutsideWorkspace)
	require.NoError(t, ws.Add(Dir{Given: dir, Real: realPath(t, dir)}))

	assert.Equal(t, "hello", readAll(t, ws.in(path), path))
	assert.Equal(t, "hello", readAll(t, ws.in(path), filepath.Join(realPath(t, dir), "a.txt")))
	_, err = ws.Open(path)
	require.ErrorIs(t, err, ErrOutsideWorkspace)
	require.ErrorIs(t, ws.WriteFile(path, nil), ErrOutsideWorkspace)
	require.NoError(t, ws.in(path).WriteFile(filepath.Join(dir, "new", "b.txt"), []byte("b")))
	assert.Equal(t, "b", readContent(t, filepath.Join(dir, "new", "b.txt")))
	got, err := ws.in(path).Target(path)
	require.NoError(t, err)
	assert.Equal(t, policy.Target{Path: path, Real: filepath.Join(realPath(t, dir), "a.txt")}, got)
	assert.True(t, ws.in(path).extra)
	assert.False(t, ws.in("a.txt").extra)
}

func TestRemoveDropsAnAddedDirectorysReach(t *testing.T) {
	start := t.TempDir()
	writeFile(t, filepath.Join(start, "s.txt"), "start")
	ws := newWorkspace(t, start, nil)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "hello")
	path := filepath.Join(dir, "a.txt")
	d := Dir{Given: dir, Real: realPath(t, dir)}
	require.NoError(t, ws.Add(d))
	view := ws.in(path)

	assert.False(t, ws.Remove(Dir{Given: start, Real: realPath(t, start)}), "the start directory is not an added one")
	assert.False(t, ws.Remove(Dir{Given: "/nowhere", Real: "/nowhere"}))
	assert.True(t, ws.Remove(d))

	_, err := ws.in(path).Open(path)
	require.ErrorIs(t, err, ErrOutsideWorkspace)
	assert.Equal(t, "hello", readAll(t, view, path), "a view taken before the removal still reads")
	assert.Equal(t, "start", readAll(t, ws, filepath.Join(start, "s.txt")))
	assert.False(t, ws.Remove(d))
	require.NoError(t, ws.Add(d))
	assert.Equal(t, "hello", readAll(t, ws.in(path), path))
}

func TestAddedDirectoryRefusesProtectedStores(t *testing.T) {
	home, kopiHome := syntheticHome(t)
	ws := newWorkspace(t, t.TempDir(), protectedStores(home, kopiHome))
	require.NoError(t, ws.Add(Dir{Given: home, Real: realPath(t, home)}))

	for _, path := range []string{
		filepath.Join(home, ".ssh", "id_x"),
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".claude.json"),
		filepath.Join(kopiHome, "config.json"),
	} {
		t.Run(path, func(t *testing.T) {
			view := ws.in(path)
			f, err := view.Open(path)
			require.ErrorIs(t, err, ErrProtected)
			assert.Nil(t, f)
			require.ErrorIs(t, view.WriteFile(path, []byte("x")), ErrProtected)
		})
	}
	require.ErrorIs(t, ws.in(filepath.Join(home, ".netrc")).WriteFile(filepath.Join(home, ".netrc"), []byte("x")), ErrProtected)
	assert.Equal(t, "TOKEN=1", readAll(t, ws.in(filepath.Join(home, ".env")), filepath.Join(home, ".env")))
}

func TestAddedDirectoryPreparedWritePinsParent(t *testing.T) {
	home, kopiHome := syntheticHome(t)
	require.NoError(t, os.Mkdir(filepath.Join(home, "ordinary"), 0o755))
	ws := newWorkspace(t, t.TempDir(), []string{kopiHome})
	require.NoError(t, ws.Add(Dir{Given: home, Real: realPath(t, home)}))
	path := filepath.Join(home, "ordinary", "missing", "file")
	view := ws.in(path)
	dest, err := view.prepare(path)
	require.NoError(t, err)
	defer func() { dest.parent.Close() }()
	require.NoError(t, os.Rename(filepath.Join(home, "ordinary"), filepath.Join(home, "pinned")))
	require.NoError(t, os.Symlink("kopi-home", filepath.Join(home, "ordinary")))

	require.ErrorIs(t, dest.write(view, []byte("new")), ErrProtected)
	assert.Equal(t, []string{"missing"}, listDir(t, filepath.Join(home, "pinned")))
	assert.Empty(t, listDir(t, filepath.Join(home, "pinned", "missing")))
	assert.Equal(t, "{}", readContent(t, filepath.Join(kopiHome, "config.json")))
}

func TestAddedDirectoryTargetFollowsItsSymlinkAfterRepoint(t *testing.T) {
	parent := t.TempDir()
	realParent := realPath(t, parent)
	require.NoError(t, os.Mkdir(filepath.Join(parent, "data"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(parent, "other"), 0o755))
	link := filepath.Join(parent, "proj")
	require.NoError(t, os.Symlink("data", link))
	ws := newWorkspace(t, t.TempDir(), nil)
	require.NoError(t, ws.Add(Dir{Given: link, Real: realPath(t, link)}))
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Symlink("other", link))

	path := filepath.Join(link, "secrets", "x")
	view := ws.in(path)
	got, err := view.Target(path)
	require.NoError(t, err)
	assert.Equal(t, path, got.Path)
	assert.Equal(t, filepath.Join(realParent, "data", "secrets", "x"), got.Real)
	require.NoError(t, view.WriteFile(path, []byte("written")))
	assert.Equal(t, "written", readContent(t, got.Real))
	assert.Empty(t, listDir(t, filepath.Join(parent, "other")))
}

func TestAddedDirectoryTargetIsTheFileOpenReads(t *testing.T) {
	dir, realDir := symlinkDotDotLayout(t)
	ws := newWorkspace(t, t.TempDir(), nil)
	require.NoError(t, ws.Add(Dir{Given: dir, Real: realPath(t, dir)}))
	path := filepath.Join(dir, "docs", "link") + "/../key"

	view := ws.in(path)
	got, err := view.Target(path)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(realDir, "secrets", "key"), got.Real)
	assert.Equal(t, "secret", readAll(t, view, path))
}

func TestCanAdd(t *testing.T) {
	home, kopiHome := syntheticHome(t)
	start := filepath.Join(home, "start")
	require.NoError(t, os.MkdirAll(filepath.Join(start, "inside"), 0o755))
	ws := newWorkspace(t, start, protectedStores(home, kopiHome))
	other := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(other, "inner"), 0o755))
	require.NoError(t, ws.Add(Dir{Given: other, Real: realPath(t, other)}))
	writeFile(t, filepath.Join(other, "file.txt"), "")

	for name, tc := range map[string]struct {
		dir  string
		want error
	}{
		"start directory":      {start, ErrInWorkspace},
		"inside start":         {filepath.Join(start, "inside"), ErrInWorkspace},
		"added directory":      {other, ErrInWorkspace},
		"inside added":         {filepath.Join(other, "inner"), ErrInWorkspace},
		"protected":            {filepath.Join(home, ".ssh"), ErrProtected},
		"Kopi home":            {kopiHome, ErrProtected},
		"regular file":         {filepath.Join(other, "file.txt"), ErrNotDirectory},
		"below a regular file": {filepath.Join(other, "file.txt", "x"), ErrNotDirectory},
		"missing":              {filepath.Join(home, "missing"), fs.ErrNotExist},
		"parent of start":      {home, nil},
		"unrelated directory":  {t.TempDir(), nil},
		"parent of added":      {filepath.Dir(other), nil},
	} {
		t.Run(name, func(t *testing.T) {
			err := ws.CanAdd(tc.dir)
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
		})
	}
	require.NoError(t, os.Mkdir(filepath.Join(kopiHome, "sub"), 0o755))
	require.ErrorIs(t, ws.CanAdd(filepath.Join(kopiHome, "sub")), ErrProtected)
	require.NoError(t, os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(other, "link")))
	require.ErrorIs(t, ws.CanAdd(filepath.Join(other, "link")), ErrProtected)
}

func TestAddRefusesTraversalThroughProtectedStore(t *testing.T) {
	home, kopiHome := syntheticHome(t)
	outside := realPath(t, t.TempDir())
	writeFile(t, filepath.Join(outside, "file"), "outside")
	require.NoError(t, os.Symlink(outside, filepath.Join(kopiHome, "outward")))
	require.NoError(t, os.Symlink(kopiHome, filepath.Join(home, "home-alias")))
	require.NoError(t, os.Symlink(filepath.Join(kopiHome, "outward"), filepath.Join(home, "indirect")))
	ws := newWorkspace(t, t.TempDir(), []string{kopiHome})

	for _, given := range []string{
		filepath.Join(kopiHome, "outward"),
		filepath.Join(home, "home-alias", "outward"),
		filepath.Join(home, "indirect"),
		filepath.Join(kopiHome, "outward") + "/..",
	} {
		t.Run(given, func(t *testing.T) {
			real := realPath(t, given)
			require.ErrorIs(t, ws.CanAdd(given), ErrProtected)
			require.ErrorIs(t, ws.Add(Dir{Given: given, Real: real}), ErrProtected)
			assert.Empty(t, ws.more.dirs)
			path := given + "/file"
			_, err := ws.in(path).Open(path)
			assert.ErrorIs(t, err, ErrOutsideWorkspace)
		})
	}

	alias := filepath.Join(home, "ordinary-alias")
	require.NoError(t, os.Symlink(outside, alias))
	require.NoError(t, ws.CanAdd(alias))
	require.NoError(t, ws.Add(Dir{Given: alias, Real: outside}))
	assert.Equal(t, "outside", readAll(t, ws.in(alias+"/file"), alias+"/file"))
}

func TestCanAddRefusesAnAddedDirectoryInAnotherCase(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only darwin respells names as on disk")
	}
	parent := realPath(t, t.TempDir())
	onDisk := filepath.Join(parent, "Other")
	require.NoError(t, os.MkdirAll(filepath.Join(onDisk, "inner"), 0o755))
	ws := newWorkspace(t, t.TempDir(), nil)
	require.NoError(t, ws.Add(Dir{Given: onDisk, Real: onDisk}))

	require.ErrorIs(t, ws.CanAdd(filepath.Join(parent, "other")), ErrInWorkspace)
	require.ErrorIs(t, ws.CanAdd(filepath.Join(parent, "OTHER", "inner")), ErrInWorkspace)
}

func TestAddRefusesWhatCanAddRefuses(t *testing.T) {
	ws := newWorkspace(t, t.TempDir(), nil)
	dir := addedDir(t, ws)

	require.ErrorIs(t, ws.Add(Dir{Given: dir, Real: realPath(t, dir)}), ErrInWorkspace)
	assert.Len(t, ws.more.dirs, 1)
}

func TestAddOfTheSameDirectoryRacesOnce(t *testing.T) {
	ws := newWorkspace(t, t.TempDir(), nil)
	dir := t.TempDir()
	real := realPath(t, dir)
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for range cap(errs) {
		wg.Go(func() { errs <- ws.Add(Dir{Given: dir, Real: real}) })
	}
	wg.Wait()
	close(errs)

	added := 0
	for err := range errs {
		if err == nil {
			added++
			continue
		}
		require.ErrorIs(t, err, ErrInWorkspace)
	}
	assert.Equal(t, 1, added)
}

func TestAddedDirectorySpellings(t *testing.T) {
	ws := newWorkspace(t, t.TempDir(), nil)
	given := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(given, alias))
	writeFile(t, filepath.Join(given, "a.txt"), "hello")
	require.NoError(t, ws.Add(Dir{Given: alias, Real: realPath(t, given)}))

	for _, path := range []string{filepath.Join(alias, "a.txt"), filepath.Join(realPath(t, given), "a.txt")} {
		assert.Equal(t, "hello", readAll(t, ws.in(path), path), path)
	}
}

func TestAddedAliasInsideWorkspaceRoutesToPinnedRoot(t *testing.T) {
	for _, insideAdded := range []bool{false, true} {
		t.Run(fmt.Sprintf("insideAdded=%t", insideAdded), func(t *testing.T) {
			start := realPath(t, t.TempDir())
			other := realPath(t, t.TempDir())
			outside := realPath(t, t.TempDir())
			ws := newWorkspace(t, start, nil)
			parent := start
			if insideAdded {
				parent = realPath(t, t.TempDir())
				require.NoError(t, ws.Add(Dir{Given: parent, Real: parent}))
			}
			alias := filepath.Join(parent, "external")
			require.NoError(t, os.Symlink(other, alias))
			writeFile(t, filepath.Join(other, "file"), "original")
			writeFile(t, filepath.Join(outside, "secret"), "secret")
			require.NoError(t, os.Symlink(outside, filepath.Join(other, "escape")))
			require.NoError(t, ws.Add(Dir{Given: alias, Real: other}))
			path := filepath.Join(alias, "file")
			assert.Equal(t, "original", readAll(t, ws.in(path), path))
			require.NoError(t, ws.in(path).WriteFile(path, []byte("updated")))
			assert.Equal(t, "updated", readContent(t, filepath.Join(other, "file")))
			escape := filepath.Join(alias, "escape", "secret")
			_, err := ws.in(escape).Open(escape)
			require.ErrorIs(t, err, ErrOutsideWorkspace)
			require.ErrorIs(t, ws.in(escape).WriteFile(escape, []byte("changed")), ErrOutsideWorkspace)
			assert.Equal(t, "secret", readContent(t, filepath.Join(outside, "secret")))
			require.NoError(t, os.Remove(alias))
			require.NoError(t, os.Symlink(outside, alias))
			assert.Equal(t, "updated", readAll(t, ws.in(path), path))
			require.NoError(t, ws.in(path).WriteFile(path, []byte("pinned")))
			assert.Equal(t, "pinned", readContent(t, filepath.Join(other, "file")))
			assert.NoFileExists(t, filepath.Join(outside, "file"))
			assert.Same(t, ws, ws.in("external/file"))
		})
	}
}

func TestAddedDirectoryPreservesSymlinkDotDotSpelling(t *testing.T) {
	parent := realPath(t, t.TempDir())
	start := filepath.Join(parent, "start")
	real := filepath.Join(parent, "other")
	require.NoError(t, os.MkdirAll(filepath.Join(real, "sub"), 0o755))
	require.NoError(t, os.MkdirAll(start, 0o755))
	require.NoError(t, os.Symlink(filepath.Join(real, "sub"), filepath.Join(start, "link")))
	writeFile(t, filepath.Join(real, "file"), "real")
	writeFile(t, filepath.Join(start, "file"), "decoy")
	ws := newWorkspace(t, start, nil)
	given := filepath.Join(start, "link") + "/.."
	require.NoError(t, ws.Add(Dir{Given: given, Real: real}))
	path := given + "/file"
	view := ws.in(path)
	assert.True(t, view.extra)
	assert.Equal(t, "real", readAll(t, view, path))
	target, err := view.Target(path)
	require.NoError(t, err)
	assert.Equal(t, policy.Target{Path: filepath.Join(real, "file"), Real: filepath.Join(real, "file")}, target)
	dest, err := view.prepare(path)
	require.NoError(t, err)
	assert.Equal(t, target, dest.target)
	require.NoError(t, dest.parent.Close())
	require.NoError(t, view.WriteFile(path, []byte("updated")))
	assert.Equal(t, "updated", readContent(t, filepath.Join(real, "file")))
	assert.Equal(t, "decoy", readContent(t, filepath.Join(start, "file")))
	assert.Same(t, ws, ws.in(filepath.Join(start, "file")))
	require.NoError(t, os.Remove(filepath.Join(start, "link")))
	require.NoError(t, os.Symlink(start, filepath.Join(start, "link")))
	assert.Equal(t, "updated", readAll(t, ws.in(path), path))
	target, err = ws.in(path).Target(path)
	require.NoError(t, err)
	assert.Equal(t, policy.Target{Path: filepath.Join(real, "file"), Real: filepath.Join(real, "file")}, target)
}

func TestAddRefusesARealPathOfAnotherDirectory(t *testing.T) {
	ws := newWorkspace(t, t.TempDir(), nil)
	given, other := t.TempDir(), t.TempDir()

	require.Error(t, ws.Add(Dir{Given: given, Real: realPath(t, other)}))
	assert.Empty(t, ws.more.dirs)
}

func TestAddRefusesARealPathReplacedBySymlink(t *testing.T) {
	parent := t.TempDir()
	a, b := filepath.Join(parent, "a"), filepath.Join(parent, "b")
	require.NoError(t, os.Mkdir(a, 0o755))
	writeFile(t, filepath.Join(b, "secret.txt"), "secret")
	canonical := realPath(t, a)
	require.NoError(t, os.Remove(a))
	require.NoError(t, os.Symlink(b, a))
	ws := newWorkspace(t, t.TempDir(), nil)

	require.Error(t, ws.Add(Dir{Given: a, Real: canonical}))
	assert.Empty(t, ws.more.dirs)
	path := filepath.Join(canonical, "secret.txt")
	_, err := ws.Open(path)
	assert.ErrorIs(t, err, ErrOutsideWorkspace)
}

func TestAddedDirectoryRefusesSiblingPrefixAndSymlinkOut(t *testing.T) {
	parent := realPath(t, t.TempDir())
	proj := filepath.Join(parent, "proj")
	outside := realPath(t, t.TempDir())
	writeFile(t, filepath.Join(parent, "proj-x", "f"), "sibling")
	writeFile(t, filepath.Join(outside, "secret"), "secret")
	require.NoError(t, os.Mkdir(proj, 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(proj, "out")))
	ws := newWorkspace(t, t.TempDir(), nil)
	require.NoError(t, ws.Add(Dir{Given: proj, Real: proj}))

	_, err := ws.Open(filepath.Join(parent, "proj-x", "f"))
	assert.ErrorIs(t, err, ErrOutsideWorkspace)
	_, err = ws.Open(filepath.Join(proj, "out", "secret"))
	assert.ErrorIs(t, err, ErrOutsideWorkspace)
	err = ws.WriteFile(filepath.Join(proj, "out", "new"), []byte("x"))
	assert.ErrorIs(t, err, ErrOutsideWorkspace)
	assert.NoFileExists(t, filepath.Join(outside, "new"))
}

func TestAddedDirectoryIsReachedThroughBothCaseSpellings(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only darwin respells names as on disk")
	}
	parent := realPath(t, t.TempDir())
	onDisk := filepath.Join(parent, "Other")
	typed := filepath.Join(parent, "other")
	writeFile(t, filepath.Join(onDisk, "a.txt"), "hello")
	ws := newWorkspace(t, t.TempDir(), nil)
	require.NoError(t, ws.Add(Dir{Given: typed, Real: onDisk}))

	for _, dir := range []string{typed, onDisk} {
		path := filepath.Join(dir, "a.txt")
		view := ws.in(path)
		assert.Equal(t, "hello", readAll(t, view, path), path)
		got, err := view.Target(path)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(onDisk, "a.txt"), got.Real)
		require.NoError(t, view.WriteFile(filepath.Join(dir, "b.txt"), []byte("b")), path)
		assert.Equal(t, "b", readContent(t, filepath.Join(onDisk, "b.txt")))
	}
	assert.Equal(t, filepath.Join(onDisk, "x"), ws.in(typed+"/x").named("x"))
	require.ErrorIs(t, ws.CanAdd(onDisk), ErrInWorkspace)
}

func TestNestedRootsPickTheStartDirectoryFirst(t *testing.T) {
	parent := t.TempDir()
	start := filepath.Join(parent, "b")
	require.NoError(t, os.Mkdir(start, 0o755))
	ws := newWorkspace(t, start, nil)
	require.NoError(t, ws.Add(Dir{Given: parent, Real: realPath(t, parent)}))

	assert.Same(t, ws, ws.in(filepath.Join(start, "x")))
	assert.Same(t, ws, ws.in("x"))
	view := ws.in(filepath.Join(parent, "c", "x"))
	assert.True(t, view.extra)
	assert.Equal(t, realPath(t, parent), view.realDir)
}

func TestCopiesMadeBeforeTheAddReachTheAddedDirectory(t *testing.T) {
	base := newWorkspace(t, t.TempDir(), nil)
	plans := NewPlans(filepath.Join(t.TempDir(), "plans"))
	require.NoError(t, plans.Select("s1"))
	saved, outputs := newSavedOutputs(t)
	writeFile(t, filepath.Join(outputs, "o.txt"), "saved")
	copied := base.WithPlans(plans).WithOutputs(saved)
	dir := addedDir(t, base)
	path := filepath.Join(dir, "a.txt")
	writeFile(t, path, "hello")

	assert.Equal(t, "hello", readAll(t, copied.in(path), path))
	view := copied.in(path)
	assert.True(t, view.extra)
	require.NoError(t, view.WriteFile(plans.Path(), []byte("plan")))
	assert.Equal(t, "plan", readContent(t, plans.Path()))
	assert.False(t, copied.in(plans.Path()).extra)
	output := filepath.Join(outputs, "o.txt")
	dest, err := view.prepare(output)
	require.NoError(t, err)
	dest.parent.Close()
	assert.True(t, dest.output)
	require.ErrorIs(t, view.WriteFile(output, []byte("x")), ErrProtected)
}

func TestAddedDirectoryViewKeepsPlanAndOutputFiles(t *testing.T) {
	ws, plan, outputs := newPlanWorkspace(t, t.TempDir())
	home := t.TempDir()
	require.NoError(t, ws.Add(Dir{Given: home, Real: realPath(t, home)}))
	view := ws.in(filepath.Join(home, "x"))

	assert.Same(t, view.plans, ws.plans)
	assert.Same(t, view.outputs, ws.outputs)
	assert.True(t, view.isPlan(plan))
	assert.True(t, view.isOutput(filepath.Join(outputs, "o.txt")))
}

func TestInSkipsAViewWhoseMatchClimbsOut(t *testing.T) {
	parent := realPath(t, t.TempDir())
	start := filepath.Join(parent, "s")
	require.NoError(t, os.Mkdir(start, 0o755))
	writeFile(t, filepath.Join(parent, "other", "f"), "hello")
	ws := newWorkspace(t, start, nil)
	require.NoError(t, ws.Add(Dir{Given: parent, Real: parent}))
	path := filepath.Join(start, "..", "other", "f")

	view := ws.in(path)

	assert.True(t, view.extra)
	assert.Equal(t, "hello", readAll(t, view, path))
}
