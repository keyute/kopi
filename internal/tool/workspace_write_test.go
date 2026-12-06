package tool

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteFileCreatesFileAndParents(t *testing.T) {
	dir := t.TempDir()
	ws := newWorkspace(t, dir, nil)

	require.NoError(t, ws.WriteFile("a/b/c.txt", []byte("hello")))
	require.NoError(t, ws.WriteFile(filepath.Join(dir, "d.txt"), []byte("")))
	// A file created the usual way shows what the umask allows.
	reference := filepath.Join(t.TempDir(), "ref")
	require.NoError(t, os.WriteFile(reference, nil, 0o666))

	got, err := os.ReadFile(filepath.Join(dir, "a", "b", "c.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hello", string(got))
	info, err := os.Stat(filepath.Join(dir, "a", "b", "c.txt"))
	require.NoError(t, err)
	want, err := os.Stat(reference)
	require.NoError(t, err)
	assert.Equal(t, want.Mode().Perm(), info.Mode().Perm())
	assert.Equal(t, []string{"c.txt"}, listDir(t, filepath.Join(dir, "a", "b")))
	assert.Equal(t, []string{"a", "d.txt"}, listDir(t, dir))
}

func TestWriteFileReplacesKeepingMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.sh")
	writeFile(t, path, "old")
	require.NoError(t, os.Chmod(path, 0o750))
	ws := newWorkspace(t, dir, nil)

	require.NoError(t, ws.WriteFile("run.sh", []byte("new")))

	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "new", string(got))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o750), info.Mode().Perm())
	assert.Equal(t, []string{"run.sh"}, listDir(t, dir))
}

func TestWriteFileReplacesKeepingPrivateMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "private.txt")
	writeFile(t, path, "old")
	require.NoError(t, os.Chmod(path, 0o600))
	ws := newWorkspace(t, dir, nil)

	require.NoError(t, ws.WriteFile("private.txt", []byte("new")))

	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "new", string(got))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	assert.Equal(t, []string{"private.txt"}, listDir(t, dir))
}

func TestWriteFileRefusesPathsOutsideWorkspace(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "ws")
	require.NoError(t, os.Mkdir(dir, 0o755))
	writeFile(t, filepath.Join(parent, "out.txt"), "secret")
	require.NoError(t, os.Symlink(filepath.Join(parent, "out.txt"), filepath.Join(dir, "file-link")))
	require.NoError(t, os.Symlink(parent, filepath.Join(dir, "dir-link")))
	ws := newWorkspace(t, dir, nil)

	for _, path := range []string{
		"../out.txt",
		"../new.txt",
		filepath.Join(parent, "new.txt"),
		"file-link",
		"dir-link/new.txt",
	} {
		t.Run(path, func(t *testing.T) {
			err := ws.WriteFile(path, []byte("x"))
			require.ErrorIs(t, err, ErrOutsideWorkspace)
		})
	}
	got, err := os.ReadFile(filepath.Join(parent, "out.txt"))
	require.NoError(t, err)
	assert.Equal(t, "secret", string(got))
	assert.ElementsMatch(t, []string{"out.txt", "ws"}, listDir(t, parent))
}

func TestWriteFileRefusesProtectedStores(t *testing.T) {
	home, kopiHome := syntheticHome(t)
	require.NoError(t, os.Symlink(".ssh", filepath.Join(home, "link")))
	require.NoError(t, os.Symlink(filepath.Join(home, ".config", "gh", "hosts.yml"), filepath.Join(home, "gh-link")))
	ws := newWorkspace(t, home, protectedStores(home, kopiHome))
	before := listDir(t, home)

	for _, path := range []string{
		".ssh/id_x",
		".ssh/new",
		".ssh",
		"link/new",
		".claude.json",
		"kopi-home/config.json",
		// Stores that do not exist yet: the write would create them.
		".config/gh/hosts.yml",
		".codex/auth.json",
		".netrc",
		"gh-link",
		filepath.Join(home, ".docker", "config.json"),
	} {
		t.Run(path, func(t *testing.T) {
			err := ws.WriteFile(path, []byte("x"))
			require.ErrorIs(t, err, ErrProtected)
		})
	}
	assert.Equal(t, before, listDir(t, home))
	assert.Equal(t, []string{"id_x"}, listDir(t, filepath.Join(home, ".ssh")))
	got, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	require.NoError(t, err)
	assert.Equal(t, "{}", string(got))
}

func TestWriteFileRefusesCaseVariantOfMissingStore(t *testing.T) {
	home, kopiHome := syntheticHome(t)
	if _, err := os.Stat(filepath.Join(home, ".SSH")); err != nil {
		t.Skip("filesystem is case-sensitive")
	}
	ws := newWorkspace(t, home, protectedStores(home, kopiHome))
	before := listDir(t, home)

	err := ws.WriteFile(".Config/GH/hosts.yml", []byte("x"))
	require.ErrorIs(t, err, ErrProtected)
	assert.Equal(t, before, listDir(t, home))
}

func TestWriteFileWritesOutsideStores(t *testing.T) {
	home, kopiHome := syntheticHome(t)
	ws := newWorkspace(t, home, protectedStores(home, kopiHome))

	require.NoError(t, ws.WriteFile(".config/other/settings.json", []byte("{}")))
	require.NoError(t, ws.WriteFile(".ssh-notes.txt", []byte("hi")))
}

func TestWriteFileRefusesDirectory(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o755))
	ws := newWorkspace(t, dir, nil)

	for _, path := range []string{"sub", "."} {
		err := ws.WriteFile(path, []byte("x"))
		require.ErrorIs(t, err, ErrIsDirectory, path)
	}
	assert.Equal(t, []string{"sub"}, listDir(t, dir))
	assert.Empty(t, listDir(t, filepath.Join(dir, "sub")))
}

func TestWriteFileWritesThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "sub", "a.txt"), "old")
	require.NoError(t, os.Symlink("sub/a.txt", filepath.Join(dir, "link")))
	require.NoError(t, os.Symlink("sub/new.txt", filepath.Join(dir, "dangling")))
	ws := newWorkspace(t, dir, nil)

	require.NoError(t, ws.WriteFile("link", []byte("new")))
	require.NoError(t, ws.WriteFile("dangling", []byte("created")))

	got, err := os.ReadFile(filepath.Join(dir, "sub", "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "new", string(got))
	got, err = os.ReadFile(filepath.Join(dir, "sub", "new.txt"))
	require.NoError(t, err)
	assert.Equal(t, "created", string(got))
	for _, link := range []string{"link", "dangling"} {
		info, err := os.Lstat(filepath.Join(dir, link))
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&fs.ModeSymlink, link)
	}
	assert.ElementsMatch(t, []string{"a.txt", "new.txt"}, listDir(t, filepath.Join(dir, "sub")))
}

func TestPreparedWritePinsParentAcrossSymlinkReplacement(t *testing.T) {
	for _, suffix := range []string{"file", "missing/deep/file"} {
		t.Run(suffix, func(t *testing.T) {
			home, kopiHome := syntheticHome(t)
			require.NoError(t, os.Mkdir(filepath.Join(home, "ordinary"), 0o755))
			ws := newWorkspace(t, home, []string{kopiHome})
			dest, err := ws.prepareWrite("ordinary/"+suffix, "ordinary/"+suffix)
			require.NoError(t, err)
			defer func() { dest.parent.Close() }()
			before := listDir(t, kopiHome)
			start, done := make(chan struct{}), make(chan error)
			go func() {
				<-start
				if err := os.Rename(filepath.Join(home, "ordinary"), filepath.Join(home, "pinned")); err != nil {
					done <- err
					return
				}
				done <- os.Symlink("kopi-home", filepath.Join(home, "ordinary"))
			}()
			close(start)
			require.NoError(t, <-done)
			err = dest.write(ws, []byte("new"))
			if suffix == "file" {
				require.NoError(t, err)
				assert.Equal(t, "new", readContent(t, filepath.Join(home, "pinned", "file")))
			} else {
				require.ErrorIs(t, err, ErrProtected)
				assert.Equal(t, []string{"missing"}, listDir(t, filepath.Join(home, "pinned")))
				assert.Empty(t, listDir(t, filepath.Join(home, "pinned", "missing")))
			}
			assert.Equal(t, before, listDir(t, kopiHome))
			assert.Equal(t, "{}", readContent(t, filepath.Join(kopiHome, "config.json")))
		})
	}
}

func TestPrepareWriteRejectsReplacementBeforeAcquisition(t *testing.T) {
	home, kopiHome := syntheticHome(t)
	require.NoError(t, os.Mkdir(filepath.Join(home, "ordinary"), 0o755))
	ws := newWorkspace(t, home, []string{kopiHome})
	target, protected, err := ws.resolve("ordinary/missing/file")
	require.NoError(t, err)
	require.False(t, protected)
	require.NoError(t, os.Rename(filepath.Join(home, "ordinary"), filepath.Join(home, "pinned")))
	require.NoError(t, os.Symlink("kopi-home", filepath.Join(home, "ordinary")))
	rel, err := filepath.Rel(ws.realDir, target)
	require.NoError(t, err)
	dest, err := ws.prepareWrite(rel, rel)
	require.ErrorIs(t, err, ErrProtected)
	assert.Nil(t, dest)
	assert.Equal(t, []string{"config.json"}, listDir(t, kopiHome))
}

func TestPreparedWriteVetsExistingMissingChild(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "ordinary", "store")
	writeFile(t, filepath.Join(store, "config.json"), "{}")
	ws := newWorkspace(t, dir, []string{store})
	dest, err := ws.prepareWrite("ordinary/missing/deep/file", "ordinary/missing/deep/file")
	require.NoError(t, err)
	defer func() { dest.parent.Close() }()
	require.NoError(t, os.Symlink("store", filepath.Join(dir, "ordinary", "missing")))
	require.ErrorIs(t, dest.write(ws, []byte("new")), ErrProtected)
	assert.Equal(t, []string{"config.json"}, listDir(t, store))
}

func TestPreparedWriteRefusesAbsentStoreThroughInstalledSymlink(t *testing.T) {
	for _, suffix := range []string{"home", "home/config.json"} {
		t.Run(suffix, func(t *testing.T) {
			dir := t.TempDir()
			store := filepath.Join(dir, "ordinary", "store")
			require.NoError(t, os.MkdirAll(store, 0o755))
			ws := newWorkspace(t, dir, []string{filepath.Join(store, "home")})
			path := "ordinary/missing/" + suffix
			dest, err := ws.prepareWrite(path, path)
			require.NoError(t, err)
			defer func() { dest.parent.Close() }()
			require.NoError(t, os.Symlink("store", filepath.Join(dir, "ordinary", "missing")))

			assert.ErrorIs(t, dest.write(ws, []byte("new")), ErrProtected)
			assert.Empty(t, listDir(t, store))
		})
	}
}

func TestPreparedWriteRejectsNewTraversal(t *testing.T) {
	for _, replacement := range []string{"directory", "symlink"} {
		t.Run(replacement, func(t *testing.T) {
			dir := t.TempDir()
			ws := newWorkspace(t, dir, nil)
			require.NoError(t, os.Mkdir(filepath.Join(dir, "denied"), 0o755))
			dest, err := ws.prepare("missing/deep/file")
			require.NoError(t, err)
			defer func() { dest.parent.Close() }()
			if replacement == "directory" {
				require.NoError(t, os.Mkdir(filepath.Join(dir, "missing"), 0o755))
			} else {
				require.NoError(t, os.Symlink("denied", filepath.Join(dir, "missing")))
			}
			require.ErrorIs(t, dest.write(ws, []byte("new")), ErrTargetChanged)
			assert.Empty(t, listDir(t, filepath.Join(dir, "denied")))
		})
	}
}

func TestPrepareWriteRejectsUnprotectedSymlinkAfterResolution(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "allowed", "file"), "allowed")
	writeFile(t, filepath.Join(dir, "denied", "file"), "denied")
	ws := newWorkspace(t, dir, nil)
	target, err := ws.Target("allowed/file")
	require.NoError(t, err)
	require.NoError(t, os.Rename(filepath.Join(dir, "allowed"), filepath.Join(dir, "pinned")))
	require.NoError(t, os.Symlink("denied", filepath.Join(dir, "allowed")))
	rel, err := filepath.Rel(ws.realDir, target.Real)
	require.NoError(t, err)
	dest, err := ws.prepareWrite(rel, "allowed/file")
	require.ErrorIs(t, err, ErrTargetChanged)
	assert.Nil(t, dest)
	assert.Equal(t, "denied", readContent(t, filepath.Join(dir, "denied", "file")))
}

func TestPreparedEditDetectsConflicts(t *testing.T) {
	for _, change := range []string{"unchanged", "same-size", "rename-over", "deletion", "symlink"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "file")
			writeFile(t, path, "alpha")
			writeFile(t, filepath.Join(dir, "other"), "alpha")
			require.NoError(t, os.Chmod(path, 0o640))
			ws := newWorkspace(t, dir, nil)
			dest, err := ws.prepare("file")
			require.NoError(t, err)
			defer func() { dest.parent.Close() }()
			f, err := dest.open()
			require.NoError(t, err)
			defer f.Close()
			content, err := readForEdit(f, "file")
			require.NoError(t, err)
			dest.content = []byte(content)
			dest.original, err = f.Stat()
			require.NoError(t, err)
			switch change {
			case "same-size":
				require.NoError(t, os.WriteFile(path, []byte("bravo"), 0o600))
			case "rename-over":
				require.NoError(t, os.Rename(filepath.Join(dir, "other"), path))
			case "deletion":
				require.NoError(t, os.Remove(path))
			case "symlink":
				require.NoError(t, os.Remove(path))
				require.NoError(t, os.Symlink("other", path))
			}
			err = dest.write(ws, []byte("updated"))
			if change == "unchanged" {
				require.NoError(t, err)
				assert.Equal(t, "updated", readContent(t, path))
				info, err := os.Stat(path)
				require.NoError(t, err)
				assert.Equal(t, fs.FileMode(0o640), info.Mode().Perm())
			} else {
				require.ErrorIs(t, err, ErrEditConflict)
				if change == "same-size" {
					assert.Equal(t, "bravo", readContent(t, path))
				}
			}
			for _, name := range listDir(t, dir) {
				assert.NotContains(t, name, ".kopi-")
			}
		})
	}
}

func TestWriteFileLongBasename(t *testing.T) {
	dir := t.TempDir()
	name := strings.Repeat("a", 240)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("probe"), 0o600); errors.Is(err, syscall.ENAMETOOLONG) {
		t.Skip("filesystem does not support 240-byte basenames")
	} else {
		require.NoError(t, err)
	}
	require.NoError(t, os.Remove(path))
	ws := newWorkspace(t, dir, nil)
	require.NoError(t, ws.WriteFile(name, []byte("created")))
	assert.Equal(t, "created", readContent(t, path))
	require.NoError(t, os.Chmod(path, 0o640))
	require.NoError(t, ws.WriteFile(name, []byte("replaced")))
	assert.Equal(t, "replaced", readContent(t, path))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o640), info.Mode().Perm())
	assert.Equal(t, []string{name}, listDir(t, dir))
}
