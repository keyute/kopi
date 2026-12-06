//go:build unix

package tool

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteFileRefusesFIFO(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600))
	ws := newWorkspace(t, dir, nil)

	err := ws.WriteFile("pipe", []byte("x"))
	require.ErrorIs(t, err, ErrNotRegular)
	assert.Equal(t, []string{"pipe"}, listDir(t, dir))
}

func TestWriteFileLeavesNothingWhenCreateFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "ro", "a.txt"), "old")
	require.NoError(t, os.Chmod(filepath.Join(dir, "ro"), 0o555))
	t.Cleanup(func() { require.NoError(t, os.Chmod(filepath.Join(dir, "ro"), 0o755)) })
	ws := newWorkspace(t, dir, nil)

	err := ws.WriteFile("ro/a.txt", []byte("new"))
	require.ErrorIs(t, err, os.ErrPermission)
	assert.Equal(t, []string{"a.txt"}, listDir(t, filepath.Join(dir, "ro")))
	got, err := os.ReadFile(filepath.Join(dir, "ro", "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "old", string(got))
}

func TestWriteFileRemovesTempFileWhenRenameFails(t *testing.T) {
	// An immutable file can be renamed over by no one, so the temp file is
	// created and filled and only the final rename fails. Only the BSDs let an
	// unprivileged user set the flag.
	if _, err := exec.LookPath("chflags"); err != nil {
		t.Skip("chflags is not available")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ordinary", "a.txt")
	store := filepath.Join(dir, "kopi-home")
	writeFile(t, path, "old")
	writeFile(t, filepath.Join(store, "config.json"), "{}")
	require.NoError(t, exec.Command("chflags", "uchg", path).Run())
	t.Cleanup(func() { require.NoError(t, exec.Command("chflags", "nouchg", path).Run()) })
	ws := newWorkspace(t, dir, []string{store})
	dest, err := ws.prepareWrite("ordinary/a.txt", "ordinary/a.txt")
	require.NoError(t, err)
	defer func() { dest.parent.Close() }()
	require.NoError(t, os.Rename(filepath.Join(dir, "ordinary"), filepath.Join(dir, "pinned")))
	path = filepath.Join(dir, "pinned", "a.txt")
	require.NoError(t, os.Symlink("kopi-home", filepath.Join(dir, "ordinary")))

	err = dest.write(ws, []byte("new"))
	require.ErrorIs(t, err, os.ErrPermission)
	assert.Contains(t, err.Error(), "failed to replace")
	assert.Equal(t, []string{"a.txt"}, listDir(t, filepath.Join(dir, "pinned")))
	assert.Equal(t, []string{"config.json"}, listDir(t, store))
	assert.Equal(t, "old", readContent(t, path))
}
