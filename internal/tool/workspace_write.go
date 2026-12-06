package tool

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/keyute/kopi/internal/policy"
)

// WriteFile creates path, or replaces it atomically, with data. A symlink is
// written through: its target is replaced, not the link.
//
// Parent handles prevent name replacements from redirecting filesystem effects.
// A directory moved after validation still carries its handle, including if
// another process moves it into a protected store.
func (w *Workspace) WriteFile(path string, data []byte) error {
	dest, err := w.prepare(path)
	if err != nil {
		return err
	}
	defer func() { dest.parent.Close() }()
	return dest.write(w, data)
}

// prepare resolves once, then pins the canonical parent without following any
// newly installed symlinks in that traversal.
func (w *Workspace) prepare(path string) (*writeDestination, error) {
	abs := w.absolute(path)
	if dest, ok, err := w.plans.prepare(abs, path); ok {
		return dest, err
	}
	if dest, ok, err := w.outputs.prepare(abs, path); ok {
		return dest, err
	}
	rel, err := w.relative(path)
	if err != nil {
		return nil, err
	}
	target, protected, err := w.resolve(rel)
	if err != nil {
		return nil, err
	}
	if protected {
		return nil, fmt.Errorf("%w: %s", ErrProtected, path)
	}
	// resolve compares identities, so it cannot see a store that does not
	// exist yet and that this write would create.
	inStore, err := w.inProtectedPath(target)
	if err != nil {
		return nil, err
	}
	if inStore {
		return nil, fmt.Errorf("%w: %s", ErrProtected, path)
	}
	rel, err = filepath.Rel(w.realDir, target)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("%w: %s", ErrOutsideWorkspace, path)
	}
	dest, err := w.prepareWrite(rel, path)
	if err != nil {
		return nil, err
	}
	dest.target = policy.Target{Path: w.targetPath(path), Real: target}
	return dest, nil
}

type writeDestination struct {
	target          policy.Target
	original        os.FileInfo
	content         []byte
	parent          *os.Root
	rel, path, leaf string
	missing         []string
	// plan marks the plan file, which lies in a protected store on purpose.
	plan bool
	// output marks a saved output file: outside the workspace and read only.
	output bool
}

// prepareWrite pins the existing parent prefix without modifying the filesystem.
func (w *Workspace) prepareWrite(rel, path string) (*writeDestination, error) {
	parent, err := w.root.OpenRoot(".")
	if err != nil {
		return nil, fmt.Errorf("failed to open parent of %s: %w", path, err)
	}
	prefix := "."
	if err := w.checkParent(parent, prefix, path); err != nil {
		parent.Close()
		return nil, err
	}
	parts := components(filepath.Dir(rel))
	for i, name := range parts {
		child, err := parent.OpenRoot(name)
		if errors.Is(err, fs.ErrNotExist) {
			return &writeDestination{parent: parent, rel: prefix, path: path, leaf: filepath.Base(rel), missing: parts[i:]}, nil
		}
		if err != nil {
			parent.Close()
			return nil, fmt.Errorf("failed to open parent of %s: %w", path, err)
		}
		prefix = filepath.Join(prefix, name)
		err = w.checkParent(child, prefix, path)
		if err == nil {
			before, lerr := parent.Lstat(name)
			opened, serr := child.Stat(".")
			if lerr != nil || serr != nil || !before.IsDir() || !os.SameFile(before, opened) {
				child.Close()
				parent.Close()
				return nil, fmt.Errorf("%w: %s", ErrTargetChanged, path)
			}
		}
		parent.Close()
		if err != nil {
			child.Close()
			return nil, err
		}
		parent = child
	}
	return &writeDestination{parent: parent, rel: prefix, path: path, leaf: filepath.Base(rel)}, nil
}

func (w *Workspace) checkParent(parent *os.Root, rel, path string) error {
	f, err := parent.Open(".")
	if err != nil {
		return fmt.Errorf("failed to open parent of %s: %w", path, err)
	}
	defer f.Close()
	return w.check(f, rel, path)
}

// checkDestination binds absent-store protection to the pinned parent, not its
// original name: an EEXIST child may have followed a newly installed symlink.
func (d *writeDestination) checkDestination(w *Workspace, remaining []string) error {
	if d.plan {
		return nil
	}
	parent, err := d.parent.Stat(".")
	if err != nil {
		return fmt.Errorf("failed to stat parent of %s: %w", d.path, err)
	}
	for _, p := range w.protected {
		store, _, err := walk(string(filepath.Separator), p, nil)
		if errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return err
		}
		for ancestor := store; ; ancestor = filepath.Dir(ancestor) {
			info, err := os.Stat(ancestor)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("failed to check protected path: %w", err)
			}
			if err == nil && os.SameFile(parent, info) {
				target := filepath.Join(append([]string{ancestor}, remaining...)...)
				protected := store
				if runtime.GOOS == "darwin" {
					protected, target = strings.ToLower(protected), strings.ToLower(target)
				}
				if rel, err := filepath.Rel(protected, target); err == nil && filepath.IsLocal(rel) {
					return fmt.Errorf("%w: %s", ErrProtected, d.path)
				}
				break
			}
			if filepath.Dir(ancestor) == ancestor {
				break
			}
		}
	}
	return nil
}

func (d *writeDestination) write(w *Workspace, data []byte) error {
	if d.output {
		return fmt.Errorf("%w: %s", ErrProtected, d.path)
	}
	for i, name := range d.missing {
		if err := d.checkDestination(w, append(slices.Clone(d.missing[i:]), d.leaf)); err != nil {
			return err
		}
		mkdirErr := d.parent.Mkdir(name, 0o755)
		if mkdirErr != nil && !errors.Is(mkdirErr, fs.ErrExist) {
			return fmt.Errorf("failed to create parent of %s: %w", d.path, mkdirErr)
		}
		child, err := d.parent.OpenRoot(name)
		if err != nil {
			return fmt.Errorf("failed to open parent of %s: %w", d.path, err)
		}
		d.rel = filepath.Join(d.rel, name)
		// EEXIST may mean a symlink was installed; vet the opened child
		// before making any further changes through it.
		if err := w.checkParent(child, d.rel, d.path); err != nil {
			child.Close()
			return err
		}
		candidate := &writeDestination{parent: child, path: d.path}
		if err := candidate.checkDestination(w, append(slices.Clone(d.missing[i+1:]), d.leaf)); err != nil {
			child.Close()
			return err
		}
		before, lerr := d.parent.Lstat(name)
		opened, serr := child.Stat(".")
		if mkdirErr != nil || lerr != nil || serr != nil || !before.IsDir() || !os.SameFile(before, opened) {
			child.Close()
			return fmt.Errorf("%w: %s", ErrTargetChanged, d.path)
		}
		d.parent.Close()
		d.parent = child
	}
	path := d.path
	// A nil mode leaves a new file with the umask applied to 0o666.
	var mode *fs.FileMode
	info, err := d.parent.Lstat(d.leaf)
	if d.original != nil && (err != nil || !os.SameFile(d.original, info)) {
		return fmt.Errorf("%w: %s", ErrEditConflict, path)
	}

	switch {
	case err == nil && d.plan && info.Mode()&fs.ModeSymlink != 0:
		// The link is replaced, never followed.
	case err == nil && info.IsDir():
		return fmt.Errorf("%w: %s", ErrIsDirectory, path)
	case err == nil && !info.Mode().IsRegular():
		return fmt.Errorf("%w: %s", ErrNotRegular, path)
	case err == nil:
		perm := info.Mode().Perm()
		mode = &perm
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("failed to stat %s: %w", path, err)
	}
	tmp := ".kopi-" + rand.Text() + ".tmp"
	tempMode := fs.FileMode(0o666)
	if mode != nil {
		// Keep replacement data private until the original mode is restored.
		tempMode = 0o600
	}
	if err := d.checkDestination(w, []string{d.leaf}); err != nil {
		return err
	}
	f, err := d.parent.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, tempMode)
	if err != nil {
		return fmt.Errorf("failed to create temp file for %s: %w", path, err)
	}
	if err := fillTemp(f, path, data, mode); err != nil {
		_ = d.parent.Remove(tmp)
		return err
	}
	if err := d.checkDestination(w, []string{d.leaf}); err != nil {
		_ = d.parent.Remove(tmp)
		return err
	}
	if d.original != nil {
		if err := d.checkUnchanged(); err != nil {
			_ = d.parent.Remove(tmp)
			return err
		}
	}
	if err := d.parent.Rename(tmp, d.leaf); err != nil {
		_ = d.parent.Remove(tmp)
		return fmt.Errorf("failed to replace %s: %w", path, err)
	}
	return nil
}

// fillTemp writes data to the temp file f and closes it.
func fillTemp(f *os.File, path string, data []byte, mode *fs.FileMode) error {
	var err error
	if _, werr := f.Write(data); werr != nil {
		err = fmt.Errorf("failed to write %s: %w", path, werr)
	}
	if err == nil {
		if serr := f.Sync(); serr != nil {
			err = fmt.Errorf("failed to sync %s: %w", path, serr)
		}
	}
	if err == nil && mode != nil {
		if cerr := f.Chmod(*mode); cerr != nil {
			err = fmt.Errorf("failed to set mode of %s: %w", path, cerr)
		}
	}
	if cerr := f.Close(); cerr != nil && err == nil {
		err = fmt.Errorf("failed to close %s: %w", path, cerr)
	}
	return err
}

// open acquires the leaf without reading content, and binds its identity to the
// non-symlink entry in the pinned parent.
func (d *writeDestination) open() (*os.File, error) {
	if len(d.missing) != 0 {
		return nil, fmt.Errorf("failed to open %s: %w", d.path, fs.ErrNotExist)
	}
	f, err := d.parent.OpenFile(d.leaf, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to open %s: %w", d.path, err)
	}
	opened, err := f.Stat()
	entry, lerr := d.parent.Lstat(d.leaf)
	if err != nil || lerr != nil || !os.SameFile(opened, entry) || entry.Mode()&fs.ModeSymlink != 0 {
		f.Close()
		return nil, fmt.Errorf("%w: %s", ErrTargetChanged, d.path)
	}
	if !opened.Mode().IsRegular() && !opened.IsDir() {
		f.Close()
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, d.path)
	}
	return f, nil
}

func (d *writeDestination) checkUnchanged() error {
	f, err := d.open()
	if err != nil {
		return fmt.Errorf("%w: %s", ErrEditConflict, d.path)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(d.original, info) {
		return fmt.Errorf("%w: %s", ErrEditConflict, d.path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxEditBytes+1))
	if err != nil {
		return fmt.Errorf("failed to check %s: %w", d.path, err)
	}
	if !bytes.Equal(data, d.content) {
		return fmt.Errorf("%w: %s", ErrEditConflict, d.path)
	}
	return nil
}

// checkRead retains os.Root's traversal restrictions on the original path,
// while content is read only from the prepared leaf handle.
func (w *Workspace) checkRead(dest *writeDestination, f *os.File, path string) error {
	if dest.plan || dest.output {
		return nil
	}
	rel, err := w.relative(path)
	if err != nil {
		return err
	}
	if err := w.check(f, rel, path); err != nil {
		return err
	}
	if _, err := w.root.Stat(rel); err != nil {
		return fmt.Errorf("failed to stat %s: %w", path, err)
	}
	return nil
}
