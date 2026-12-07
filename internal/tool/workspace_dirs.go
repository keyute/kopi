package tool

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
)

type added struct {
	mu   sync.Mutex
	dirs []*Workspace
}

// CanAdd reports why dir, an absolute path as typed, cannot join the workspace:
// ErrInWorkspace when it lies in the start directory or an added one,
// ErrProtected when it is or lies in a protected path, ErrNotDirectory, or a
// stat error such as fs.ErrNotExist. A parent of an existing root is accepted.
func (w *Workspace) CanAdd(dir string) error {
	w.more.mu.Lock()
	defer w.more.mu.Unlock()
	return w.canAdd(dir)
}

// Dir is a directory under its two names. An added directory is resolved once;
// the rules, the sandbox, trust and the model text take both names from here.
type Dir struct {
	Given string // absolute, as it was spelled
	Real  string // canonical: symlinks resolved, names as on disk
}

// Add makes d part of the workspace after the checks of CanAdd, which share its
// lock section so concurrent adds of one directory cannot both pass. Either
// name reaches the directory; results name Real.
func (w *Workspace) Add(d Dir) (err error) {
	w.more.mu.Lock()
	defer w.more.mu.Unlock()
	if err := w.canAdd(d.Given); err != nil {
		return err
	}
	if err := w.canAdd(d.Real); err != nil {
		return err
	}
	root, err := os.OpenRoot(d.Real)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", d.Real, err)
	}
	defer func() {
		if err != nil {
			root.Close()
		}
	}()
	// Real may have been replaced by a symlink since the caller resolved it, and
	// OpenRoot follows symlinks, so the opened root must still be Real itself and
	// the directory Given names.
	opened, err := root.Stat(".")
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", d.Real, err)
	}
	resolved, err := filepath.EvalSymlinks(d.Real)
	if err != nil {
		return fmt.Errorf("failed to resolve %s: %w", d.Real, err)
	}
	real, err := os.Lstat(d.Real)
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", d.Real, err)
	}
	given, err := os.Stat(d.Given)
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", d.Given, err)
	}
	if resolved != d.Real || !os.SameFile(opened, real) || !os.SameFile(opened, given) {
		return fmt.Errorf("%s is not the directory %s", d.Real, d.Given)
	}
	cleanReal, err := filepath.EvalSymlinks(filepath.Clean(d.Given))
	unsafeGiven := err != nil || cleanReal != d.Real
	w.more.dirs = append(w.more.dirs, &Workspace{root: root, given: d.Given, realDir: d.Real, protected: w.protected, more: &added{}, unsafeGiven: unsafeGiven})
	return nil
}

// Remove drops the added directory whose real path is d.Real and reports
// whether there was one. Its root is not closed: a running call holds a copy of
// the view (in), and os.Root closes itself once nothing references it.
func (w *Workspace) Remove(d Dir) bool {
	w.more.mu.Lock()
	defer w.more.mu.Unlock()
	i := slices.IndexFunc(w.more.dirs, func(x *Workspace) bool { return x.realDir == d.Real })
	if i < 0 {
		return false
	}
	w.more.dirs = slices.Delete(w.more.dirs, i, i+1)
	return true
}

func (w *Workspace) canAdd(dir string) error {
	resolved, err := filepath.EvalSymlinks(dir)
	if err == nil {
		var info os.FileInfo
		if info, err = os.Stat(resolved); err == nil && !info.IsDir() {
			return ErrNotDirectory
		}
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fs.ErrNotExist
	case errors.Is(err, syscall.ENOTDIR):
		return ErrNotDirectory
	case err != nil:
		return fmt.Errorf("failed to resolve %s: %w", dir, err)
	}
	var roots []os.FileInfo
	for _, root := range append([]*Workspace{w}, w.more.dirs...) {
		info, err := root.root.Stat(".")
		if err != nil {
			return fmt.Errorf("failed to stat %s: %w", root.realDir, err)
		}
		roots = append(roots, info)
	}
	if _, ok, err := insideStore(resolved, roots); err != nil {
		return err
	} else if ok {
		return ErrInWorkspace
	}
	stores, err := w.statProtected()
	if err != nil {
		return err
	}
	if _, ok, err := insideStore(resolved, stores); err != nil {
		return err
	} else if ok {
		return ErrProtected
	}
	if _, ok, err := walk(string(filepath.Separator), dir, func(info os.FileInfo) bool {
		return isStore(stores, info)
	}); err != nil {
		return err
	} else if ok {
		return ErrProtected
	}
	return nil
}
