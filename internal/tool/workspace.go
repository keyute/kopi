package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/keyute/kopi/internal/policy"
)

// rootEscapeMessage is the text of os.Root's unexported errPathEscapes. Go
// exports no sentinel for it (os.ErrPathEscapes exists only in os's own
// tests), so the inner error of the *fs.PathError is compared by text.
const rootEscapeMessage = "path escapes from parent"

type Workspace struct {
	root *os.Root
	// given is the absolute workspace path as passed to NewWorkspace; realDir
	// is its symlink-resolved form. Absolute paths may be expressed against
	// either.
	given, realDir string
	// protected holds paths, not identities: stores are rewritten by
	// rename-over (new inode) and may appear after startup, so they are
	// stat'd afresh on every Open.
	protected []string
	// plans, when set, makes the root session's plan file reachable although it
	// lies in a protected store.
	plans *Plans
	// outputs, when set, makes the session's saved output files reachable, read
	// only, although they lie in a protected store.
	outputs *Outputs
	// more lists the directories added after start; copies of the base
	// workspace share it, so a copy made before an add reaches them too.
	more *added
	// extra marks a view of an added directory: results give absolute paths.
	extra bool
	// unsafeGiven means cleaning the given spelling names another directory.
	unsafeGiven bool
}

// WithOutputs returns a copy of w that also reaches o's saved output files.
func (w *Workspace) WithOutputs(o *Outputs) *Workspace {
	c := *w
	c.outputs = o
	return &c
}

// WithPlans returns a copy of w that also reaches plans' current plan file.
func (w *Workspace) WithPlans(p *Plans) *Workspace {
	c := *w
	c.plans = p
	return &c
}

func NewWorkspace(dir string, protected []string) (*Workspace, error) {
	given, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve workspace %s: %w", dir, err)
	}
	realDir, err := filepath.EvalSymlinks(given)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve workspace %s: %w", dir, err)
	}
	for _, p := range protected {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("protected path %q is not absolute", p)
		}
	}
	root, err := os.OpenRoot(realDir)
	if err != nil {
		return nil, fmt.Errorf("failed to open workspace %s: %w", dir, err)
	}
	return &Workspace{root: root, given: given, realDir: realDir, protected: protected, more: &added{}}, nil
}

func (w *Workspace) Open(path string) (*os.File, error) {
	rel, err := w.relative(path)
	if err != nil {
		return nil, err
	}
	// O_NONBLOCK stops a FIFO open from waiting for a writer, which nothing
	// could interrupt; it has no effect on regular files and directories.
	f, err := w.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		// The protected check runs before the failure is reported, so a path
		// into a protected store is refused alike whether or not it exists.
		_, protected, rerr := w.resolve(rel)
		if rerr != nil {
			return nil, rerr
		}
		if protected {
			return nil, fmt.Errorf("%w: %s", ErrProtected, path)
		}
		if pe, ok := errors.AsType[*fs.PathError](err); ok {
			if pe.Err.Error() == rootEscapeMessage {
				return nil, fmt.Errorf("%w: %s", ErrOutsideWorkspace, path)
			}
			err = pe.Err
		}
		return nil, fmt.Errorf("failed to open %s: %w", path, err)
	}
	if err := w.check(f, rel, path); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// ReadFile returns the content of the file at path, as a Read of it would:
// through the same preparation and checks, so a link that leaves the
// directory, a protected path and a file that is not regular are refused. path
// is absolute, in the start directory or an added one, and resolved: a link
// anywhere in it is refused too, so the caller's checks of path hold for what
// is read.
func (w *Workspace) ReadFile(path string) ([]byte, error) {
	dest, f, err := w.openRead(path)
	if err != nil {
		return nil, err
	}
	defer dest.parent.Close()
	defer f.Close()
	if dest.target.Real != path {
		return nil, fmt.Errorf("%w: %s", ErrTargetChanged, path)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	return b, nil
}

// openRead prepares path, opens it and runs the checks a Read passes. On
// success the caller closes both the file and dest.parent.
func (w *Workspace) openRead(path string) (*writeDestination, *os.File, error) {
	w = w.in(path)
	dest, err := w.prepare(path)
	if err != nil {
		return nil, nil, err
	}
	f, err := dest.open()
	if err != nil {
		dest.parent.Close()
		return nil, nil, err
	}
	if err := w.checkRead(dest, f, path); err != nil {
		f.Close()
		dest.parent.Close()
		return nil, nil, err
	}
	return dest, f, nil
}

// RealDir is the start directory with its symlinks resolved, the prefix of
// every Real path a target in it carries.
func (w *Workspace) RealDir() string { return w.realDir }

// Shown is path as a transcript names it: relative to the start directory when
// inside it, else as written.
func (w *Workspace) Shown(path string) string { return w.shown(path) }

// absolute is path resolved against the directory the workspace was given.
func (w *Workspace) absolute(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(w.given, path)
}

// targetPath avoids attributing a symlink/.. spelling to the unrelated path
// that lexical cleaning would produce in the permission rules.
func (w *Workspace) targetPath(path string) string {
	if w.unsafeGiven && filepath.IsAbs(path) {
		view := *w
		view.realDir = view.given
		if rel, err := view.relative(path); err == nil {
			return filepath.Join(w.realDir, rel)
		}
	}
	return filepath.Clean(w.absolute(path))
}

// Close closes the start directory and every added one.
func (w *Workspace) Close() error {
	w.more.mu.Lock()
	defer w.more.mu.Unlock()
	errs := []error{w.root.Close()}
	for _, d := range w.more.dirs {
		errs = append(errs, d.root.Close())
	}
	return errors.Join(errs...)
}

// in selects the start directory or the first added directory holding path,
// except that a more specific added spelling takes precedence over a root it
// aliases out of. Relative paths remain rooted at the start directory.
func (w *Workspace) in(path string) *Workspace {
	if !filepath.IsAbs(path) {
		return w
	}
	w.more.mu.Lock()
	dirs := slices.Clone(w.more.dirs)
	w.more.mu.Unlock()
	chosen := w
	depth := w.matchDepth(path)
	for _, d := range dirs {
		match := d.matchDepth(path)
		if match < 0 {
			continue
		}
		alias := *d
		alias.realDir = alias.given
		aliasDepth := alias.matchDepth(path)
		if depth < 0 || d.given != d.realDir && aliasDepth > depth {
			chosen, depth = d, match
		}
	}
	if chosen == w {
		return w
	}
	v := *chosen
	v.plans, v.outputs, v.more, v.extra = w.plans, w.outputs, w.more, true
	return &v
}

func (w *Workspace) matchDepth(path string) int {
	depth := -1
	for _, base := range []string{w.given, w.realDir} {
		view := *w
		view.given, view.realDir = base, base
		if view.holds(path) {
			depth = max(depth, len(components(base)))
		}
	}
	return depth
}

// holds reports whether the absolute path lies in w's directory without
// leaving it by "..".
func (w *Workspace) holds(path string) bool {
	rel, err := w.relative(path)
	return err == nil && filepath.IsLocal(rel)
}

// named is p, a slash-separated path below the workspace directory, as a result
// names it: absolute in a view of an added directory. An absolute p, a saved
// output file, is already so.
func (w *Workspace) named(p string) string {
	if !w.extra || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(w.realDir, filepath.FromSlash(p))
}

// Target applies no confinement: the permission rules and the tool's own Run
// decide what may be touched. Real is walked as Open and WriteFile walk it, so
// the rules judge the file the tool acts on.
func (w *Workspace) Target(path string) (policy.Target, error) {
	abs := w.absolute(path)
	if t, ok, err := w.plans.target(abs); ok {
		return t, err
	}
	if t, ok, err := w.outputs.target(abs); ok {
		return t, err
	}
	// A path inside the workspace is walked from realDir, as Open and WriteFile
	// walk it, so a repointed workspace symlink cannot split the two.
	start, rest := string(filepath.Separator), path
	if rel, err := w.relative(path); err == nil {
		start, rest = w.realDir, rel
	}
	resolved, _, err := walk(start, rest, nil)
	if err != nil {
		return policy.Target{}, err
	}
	return policy.Target{Path: w.targetPath(path), Real: resolved}, nil
}

// shown is path as a transcript names it: "plan" for the plan file, relative
// to the start directory when inside it, else as written. It does no I/O.
func (w *Workspace) shown(path string) string {
	if w.isPlan(path) {
		return "plan"
	}
	if w.isOutput(path) {
		return "output " + filepath.Base(path)
	}
	if rel, err := w.relative(path); err == nil {
		return rel
	}
	return path
}

// isPlan reports whether path names the session's plan file. It does no I/O.
func (w *Workspace) isPlan(path string) bool {
	p := w.plans.Path()
	return p != "" && filepath.Clean(w.absolute(path)) == filepath.Clean(p)
}

// isOutput reports whether path names a saved output file. It does no I/O.
func (w *Workspace) isOutput(path string) bool {
	_, ok := w.outputs.holds(w.absolute(path))
	return ok
}

// The file tools share these, so that a group counts their calls together.
var (
	readAction   = Action{Verb: "Read", One: "file", Many: "files"}
	changeAction = Action{Verb: "Changed", One: "file", Many: "files", Changes: true}
	planAction   = Action{Verb: "Edited", One: "the plan", Changes: true}
)

// planOutcome is the Display.Outcome of a tool changing a file_path: a group
// names the plan as such, any other path keeps the tool's own action. The done
// title is the tool's.
func (w *Workspace) planOutcome(raw json.RawMessage, _ string) (string, Action) {
	var args struct {
		FilePath string `json:"file_path"`
	}
	_ = json.Unmarshal(raw, &args)
	if w.isPlan(args.FilePath) {
		return "", planAction
	}
	return "", Action{}
}

// fileSubject is the Display.Subject of a tool acting on a file_path: the file
// as a row names it, cleaned so that one file written two ways counts once.
func (w *Workspace) fileSubject(raw json.RawMessage, _ string) string {
	var args struct {
		FilePath string `json:"file_path"`
	}
	_ = json.Unmarshal(raw, &args)
	if args.FilePath == "" {
		return ""
	}
	return filepath.Clean(w.shown(args.FilePath))
}

func (w *Workspace) relative(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return path, nil
	}
	// filepath.Rel would clean the path, applying a ".." before the symlink it
	// follows has been expanded. Preserve the suffix, including dot components
	// and trailing separators that require the preceding name to be a directory.
	parts := components(path)
	for _, base := range []string{w.given, w.realDir} {
		prefix := components(base)
		if len(parts) >= len(prefix) && slices.Equal(parts[:len(prefix)], prefix) {
			if len(prefix) == 0 {
				if rest := strings.TrimLeft(path, string(filepath.Separator)); rest != "" {
					return rest, nil
				}
				return ".", nil
			}
			raw := strings.Split(path, string(filepath.Separator))
			matched := 0
			for i, name := range raw {
				if name == "" || name == "." {
					continue
				}
				matched++
				if matched == len(prefix) {
					rest := strings.TrimLeft(strings.Join(raw[i+1:], string(filepath.Separator)), string(filepath.Separator))
					if len(components(rest)) == 0 {
						return ".", nil
					}
					return rest, nil
				}
			}
		}
	}
	return "", fmt.Errorf("%w: %s", ErrOutsideWorkspace, path)
}

// components splits path into its names, dropping the empty and "." ones and
// keeping "..".
func components(path string) []string {
	return slices.DeleteFunc(strings.Split(path, string(filepath.Separator)), func(name string) bool {
		return name == "" || name == "."
	})
}

// check runs after f was opened through os.Root. It refuses f if resolving
// rel enters a protected entry, if f is not the file rel resolves to now, or
// if it is neither a regular file nor a directory.
func (w *Workspace) check(f *os.File, rel, path string) error {
	target, protected, err := w.resolve(rel)
	if err != nil {
		return err
	}
	if protected {
		return fmt.Errorf("%w: %s", ErrProtected, path)
	}
	opened, err := f.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", path, err)
	}
	resolved, err := os.Lstat(target)
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", path, err)
	}
	// rel was resolved after os.Root opened it, so a rename or symlink swap in
	// between could make the protected check judge a different file than the
	// one handed back; requiring the same identity binds the check to f.
	if !os.SameFile(opened, resolved) {
		return fmt.Errorf("%w: %s", ErrOutsideWorkspace, path)
	}
	if !opened.Mode().IsRegular() && !opened.IsDir() {
		return fmt.Errorf("%w: %s", ErrNotRegular, path)
	}
	return nil
}

// resolve walks rel from the workspace and returns the real path reached and
// whether any step lies in a protected entry. Every step is checked, not only
// the end, so a path that fails or leaves again inside a store (a dangling or
// outward symlink there) is refused too, and a store's contents cannot be
// probed through error kinds.
//
// The workspace may be the user's home, so stores can lie inside it. Identity
// is compared with os.SameFile rather than path prefixes because APFS is
// case-insensitive (~/.SSH is ~/.ssh) and symlinks can name a store under
// another spelling.
func (w *Workspace) resolve(rel string) (string, bool, error) {
	stores, err := w.statProtected()
	if err != nil {
		return "", false, err
	}
	isProtected := func(info os.FileInfo) bool { return isStore(stores, info) }
	// The workspace may itself lie inside a store. Every ancestor of a later
	// step is one of these or an earlier step, so steps need no ancestor walk.
	if p, ok, err := insideStore(w.realDir, stores); err != nil || ok {
		return p, ok, err
	}
	return walk(w.realDir, rel, isProtected)
}

// insideStore returns the first of dir and its ancestors that is one of stores.
func insideStore(dir string, stores []os.FileInfo) (string, bool, error) {
	for p := dir; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil {
			return "", false, fmt.Errorf("failed to stat %s: %w", p, err)
		}
		if isStore(stores, info) {
			return p, true, nil
		}
		if filepath.Dir(p) == p {
			return "", false, nil
		}
	}
}
