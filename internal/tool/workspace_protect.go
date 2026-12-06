package tool

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
)

// maxSymlinks bounds symlink expansion in resolve; os.Root gives up after the
// same number (rootMaxSymlinks in go1.27).
const maxSymlinks = 8

// inProtectedPath reports whether target lies lexically in a protected path,
// itself walked to its real path. APFS is case-insensitive, so darwin compares
// case-folded.
func (w *Workspace) inProtectedPath(target string) (bool, error) {
	for _, p := range w.protected {
		store, _, err := walk(string(filepath.Separator), p, nil)
		if errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return false, err
		}
		if runtime.GOOS == "darwin" {
			store, target = strings.ToLower(store), strings.ToLower(target)
		}
		if rel, err := filepath.Rel(store, target); err == nil && filepath.IsLocal(rel) {
			return true, nil
		}
	}
	return false, nil
}

// walk follows path from dir, a real directory, one component at a time as
// os.Root does: each symlink is expanded before a later ".." is applied, so
// path must not be cleaned first. A missing component is taken as the
// directory WriteFile would create, and the walk goes on past it. stop, if not
// nil, sees every existing step that is not a symlink; walk returns that step
// and true as soon as stop reports true. Failures other than a missing
// component are returned, so callers fail closed.
func walk(dir, path string, stop func(os.FileInfo) bool) (string, bool, error) {
	sep := string(filepath.Separator)
	dest := dir
	parts := strings.Split(path, sep)
	mustBeDir := false
	for links := 0; len(parts) > 0; {
		name := parts[0]
		parts = parts[1:]
		mustBeDir = name == "" || name == "." || name == ".."
		switch name {
		case "", ".":
			continue
		case "..":
			dest = filepath.Dir(dest)
			continue
		}
		next := filepath.Join(dest, name)
		info, err := os.Lstat(next)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			dest = next
			continue
		case err != nil:
			return "", false, fmt.Errorf("failed to resolve %s: %w", path, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			links++
			if links > maxSymlinks {
				return "", false, fmt.Errorf("failed to resolve %s: %w", path, syscall.ELOOP)
			}
			link, err := os.Readlink(next)
			if err != nil {
				return "", false, fmt.Errorf("failed to resolve %s: %w", path, err)
			}
			if filepath.IsAbs(link) {
				dest = sep
			}
			parts = append(strings.Split(link, sep), parts...)
			continue
		}
		dest = next
		if stop != nil && stop(info) {
			return dest, true, nil
		}
		if len(parts) > 0 && !info.IsDir() {
			return "", false, fmt.Errorf("failed to resolve %s: %w", path, syscall.ENOTDIR)
		}
	}
	// Terminal separators and dot components require a directory even when
	// missing components were walked as parents that WriteFile could create.
	if mustBeDir {
		info, err := os.Stat(dest)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
			err = syscall.ENOTDIR
		}
		if err != nil {
			return "", false, fmt.Errorf("failed to resolve %s: %w", path, err)
		}
	}
	return dest, false, nil
}

// isStore reports whether info is one of stores.
func isStore(stores []os.FileInfo, info os.FileInfo) bool {
	return slices.ContainsFunc(stores, func(s os.FileInfo) bool { return os.SameFile(info, s) })
}

// statProtected returns the current identities of the protected paths that
// exist. Any other stat failure is returned so the caller fails closed rather
// than treating an unknown store as absent.
func (w *Workspace) statProtected() ([]os.FileInfo, error) {
	var stores []os.FileInfo
	for _, p := range w.protected {
		info, err := os.Stat(p)
		// ENOTDIR means a parent is not a directory, so the path cannot name a
		// store any more than a missing one can.
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("failed to check protected path: %w", err)
		}
		stores = append(stores, info)
	}
	return stores, nil
}
