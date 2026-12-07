// Package instruction finds and reads the instruction files Kopi adds to the
// model's instructions.
package instruction

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const FileName = "AGENTS.md"

// Root is a folder whose project files are loaded only when it is trusted.
type Root struct {
	Dir     string
	Trusted bool
}

type File struct{ Path, Text string }

// Format is how the model reads f.
func Format(f File) string {
	return "Instructions from " + f.Path + ":\n" + f.Text
}

// Group holds the files found from one directory: Kopi's home (the global
// file's directory) or a root's Dir.
type Group struct {
	Dir    string
	Global bool
	Files  []File
}

// Find lists dir's project files, outermost first; it reads none of them. The
// search runs from the nearest directory at or above dir holding a .git (a
// directory or a worktree's file) down to dir, or covers dir alone when there
// is none. Each directory contributes its AGENTS.md, else its first fallback
// that is a regular file.
func Find(dir string, fallbacks []string) []string {
	var dirs []string
	for d := dir; ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			break
		}
		if filepath.Dir(d) == d {
			dirs = []string{dir}
			break
		}
	}
	slices.Reverse(dirs)
	var files []string
	for _, d := range dirs {
		if path := pick(d, fallbacks, isRegular); path != "" {
			files = append(files, path)
		}
	}
	return files
}

// pick is dir's instruction file: its AGENTS.md, else its first fallback that
// usable accepts; "" when it has none.
func pick(dir string, fallbacks []string, usable func(path string) bool) string {
	for _, name := range append([]string{FileName}, fallbacks...) {
		if path := filepath.Join(dir, name); usable(path) {
			return path
		}
	}
	return ""
}

// Nested hands out the instruction files of the directories a tool call
// reaches below a trusted root, each once until Reset. It belongs to one
// session. It holds its mutex while it calls the functions of NestedSource, so
// they must not call back into it.
type Nested struct {
	src NestedSource

	mu   sync.Mutex
	sent map[string]bool
}

// NestedSource is what Nested asks of the session it serves.
type NestedSource struct {
	// Roots lists the trusted roots now, by resolved path.
	Roots func() []string
	// Held reports a file the session already has.
	Held func(path string) bool
	// Untrusted reports a directory a saved decision distrusts.
	Untrusted func(dir string) bool
	// Refused reports a file, by its name and its resolved path, that the rules
	// do not let a Read reach unasked.
	Refused func(path, real string) bool
	// Read returns the content of a resolved path under the checks a Read of it
	// passes.
	Read func(real string) ([]byte, error)
	// Fallbacks are the names read where AGENTS.md is missing.
	Fallbacks []string
}

// NewNested returns a Nested over src.
func NewNested(src NestedSource) *Nested {
	return &Nested{src: src, sent: map[string]bool{}}
}

// Take returns the files not sent yet of each directory strictly below a root
// down to path's directory, outermost first, and marks them sent. path is
// resolved. A directory's file is the first of its names that is present,
// whatever it links to: a link that is broken, leaves the roots it was found
// under or is refused yields nothing, never the next name. A file that is path
// itself is marked sent and not returned: the model reads it already. A file
// that is left out is not marked; one that cannot be read is also logged.
func (n *Nested) Take(path string) []File {
	n.mu.Lock()
	defer n.mu.Unlock()
	var dirs, found []string
	for _, root := range n.src.Roots() {
		below := false
		for d := filepath.Dir(path); d != root && filepath.IsLocal(relTo(root, d)); d = filepath.Dir(d) {
			dirs = append(dirs, d)
			below = true
		}
		if below {
			found = append(found, root)
		}
	}
	// Every directory is an ancestor of path's, so a parent sorts before its
	// children.
	slices.Sort(dirs)
	var files []File
	for _, d := range slices.Compact(dirs) {
		file := pick(d, n.src.Fallbacks, isRegularOrLink)
		if file == "" || n.sent[file] || n.src.Held(file) || n.src.Untrusted(d) {
			continue
		}
		real, err := filepath.EvalSymlinks(file)
		if err != nil {
			continue
		}
		if real == path {
			n.sent[file] = true
			continue
		}
		if !slices.ContainsFunc(found, func(root string) bool { return filepath.IsLocal(relTo(root, real)) }) || n.src.Refused(file, real) {
			continue
		}
		b, err := n.src.Read(real)
		if err != nil {
			slog.Warn("failed to read nested instruction file", "path", file, "error", err)
			continue
		}
		n.sent[file] = true
		if text := strings.TrimSpace(string(b)); text != "" {
			files = append(files, File{Path: file, Text: text})
		}
	}
	return files
}

// Reset forgets what was sent.
func (n *Nested) Reset() {
	n.mu.Lock()
	defer n.mu.Unlock()
	clear(n.sent)
}

// relTo is path relative to dir, or ".." when it is not inside it.
func relTo(dir, path string) string {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return ".."
	}
	return rel
}

// Load returns the global file's group, then one group per trusted root, in
// order. A file that cannot be read is left out and reported; none is fatal.
// A path is loaded at most once, in the first group that lists it.
func Load(globalFile string, roots []Root, fallbacks []string) ([]Group, []error) {
	var groups []Group
	var errs []error
	loaded := map[string]bool{}
	add := func(dir string, global bool, paths []string) {
		g := Group{Dir: dir, Global: global}
		for _, path := range paths {
			if loaded[path] {
				continue
			}
			loaded[path] = true
			b, err := os.ReadFile(path)
			if err != nil {
				errs = append(errs, fmt.Errorf("failed to read instruction file %s: %w", path, err))
				continue
			}
			if text := strings.TrimSpace(string(b)); text != "" {
				g.Files = append(g.Files, File{Path: path, Text: text})
			}
		}
		if len(g.Files) > 0 {
			groups = append(groups, g)
		}
	}
	var global []string
	if isRegular(globalFile) {
		global = []string{globalFile}
	}
	add(filepath.Dir(globalFile), true, global)
	for _, r := range roots {
		if r.Trusted {
			add(r.Dir, false, Find(r.Dir, fallbacks))
		}
	}
	return groups, errs
}

func isRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// isRegularOrLink reports that path is a regular file or a link, whatever the
// link points to: the nested walk never looks at what a link names to choose.
func isRegularOrLink(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && (fi.Mode().IsRegular() || fi.Mode()&os.ModeSymlink != 0)
}
