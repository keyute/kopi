package sandbox

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/keyute/kopi/internal/policy"
)

const sandboxExec = "/usr/bin/sandbox-exec"

var (
	//go:embed codex/base.sbpl
	basePolicy string
	//go:embed codex/preferences.sbpl
	preferencesPolicy string
	//go:embed codex/network.sbpl
	networkPolicy string
	//go:embed codex/deny.sbpl
	denyPolicy string
)

// openNetwork follows networkPolicy when Network is set.
const openNetwork = `
; Kopi addition: IP networking only. Unix sockets (Docker, ssh-agent) stay
; unreachable, apart from the one DNS resolution needs.
(allow network-bind (local ip "*:*"))
(allow network-inbound (local ip "*:*"))
(allow network-outbound (remote ip "*:*"))
(allow network-outbound (remote unix-socket (path-literal "/private/var/run/mDNSResponder")))
`

// proxyNetwork follows networkPolicy when Proxy is set. Command defines PROXY
// as localhost:<port> of that command's proxy listener, the only port allowed.
// Seatbelt's localhost is every address of this machine (see localNetwork), so
// the port is allowed on addresses the proxy does not hold.
const proxyNetwork = `
; Kopi addition: outbound only to the filtering proxy's port.
(allow network-outbound (remote ip (param "PROXY")))
`

// localNetwork follows networkPolicy when LocalBinding is set and Network is not.
// Seatbelt takes only * or localhost as a host, and localhost matches every
// address of this machine and the any-address, so no rule confines this to
// loopback. Addresses of other machines stay refused.
const localNetwork = `
; Kopi addition: this machine's own addresses, to listen and to connect.
(allow network-bind (local ip "*:*"))
(allow network-inbound (local ip "localhost:*"))
(allow network-outbound (remote ip "localhost:*"))
`

// probe fails when sandbox-exec is missing or cannot apply a profile, as when
// Kopi itself runs under Seatbelt: profiles do not nest.
func probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, sandboxExec, "-p", "(version 1)(allow default)", "/usr/bin/true")
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: failed to run %s: %w: %s", ErrUnavailable, sandboxExec, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// seatbeltPrefix returns the sandbox-exec argv that applies p. Paths and name
// patterns reach the profile only as -D parameters, so the profile text never
// needs escaping. PROXY is the one parameter defined later, by Command, for
// each command when the policy has a proxy. cache holds each path's resolved
// forms from the first time it is seen, so a symlink repointed later cannot
// move protection.
// Seatbelt applies the last matching rule: each section may only narrow the
// ones before it, and the rename protection stays last.
func seatbeltPrefix(p Policy, cache map[string][]string) []string {
	resolve := func(paths []string) []string {
		var out []string
		for _, path := range paths {
			f, ok := cache[path]
			if !ok {
				f = forms([]string{path})
				cache[path] = f
			}
			out = appendNew(out, f...)
		}
		return out
	}
	var defs []string
	define := func(prefix string, paths []string) []string {
		keys := make([]string, len(paths))
		for i, path := range paths {
			keys[i] = fmt.Sprintf("%s_%d", prefix, i)
			defs = append(defs, "-D"+keys[i]+"="+path)
		}
		return keys
	}
	read := resolve(p.DenyRead)
	protected := appendNew(slices.Clone(read), resolve(p.DenyWrite)...)
	write := define("WRITE", resolve(p.Write))
	denyRead := define("DENY_READ", read)
	denyWrite := define("DENY_WRITE", protected)
	ancestors := define("ANCESTOR", ancestors(protected))
	names := define("DENY_WRITE_NAME", nameRegexes(p.DenyWriteNames))

	literal := func(k string) string { return `(literal (param "` + k + `"))` }
	subpath := func(k string) string { return `(subpath (param "` + k + `"))` }
	exact := func(k string) string { return literal(k) + " " + subpath(k) }
	rootDir := func(k string) string { return "(require-all " + literal(k) + " (vnode-type DIRECTORY))" }

	var b strings.Builder
	b.WriteString(basePolicy)
	if len(p.DenyRead) == 0 {
		b.WriteString(preferencesPolicy)
	}
	b.WriteString("\n(allow file-read*)\n")
	rule(&b, "deny file-read*", denyRead, exact)
	rule(&b, "allow file-write*", write, subpath)
	// literal beside subpath also stops first-time creation of a missing path.
	rule(&b, "deny file-write*", denyWrite, exact)
	rule(&b, "deny file-write*", names, func(k string) string { return `(regex (param "` + k + `"))` })
	switch {
	case p.Network:
		b.WriteString(networkPolicy + openNetwork)
	case p.Proxy != nil || p.LocalBinding:
		b.WriteString(networkPolicy)
		if p.LocalBinding {
			b.WriteString(localNetwork)
		}
		if p.Proxy != nil {
			b.WriteString(proxyNetwork)
		}
	}
	b.WriteString(denyPolicy)
	// Renaming an ancestor would move a protected path out from under its
	// rule, and a missing ancestor could be planted as a symlink.
	rule(&b, "deny file-write-unlink file-write-create", ancestors, literal)
	// A write root must not be renamed away or replaced; a missing one may
	// still be created.
	rule(&b, "deny file-write-unlink", write, rootDir)

	return append([]string{sandboxExec, "-p", b.String()}, append(defs, "--")...)
}

// rule writes one rule with a filter per key, and nothing when keys is empty:
// a rule without filters would apply to every path.
func rule(b *strings.Builder, head string, keys []string, filter func(string) string) {
	if len(keys) == 0 {
		return
	}
	b.WriteString("(" + head)
	for _, k := range keys {
		b.WriteString("\n  " + filter(k))
	}
	b.WriteString(")\n")
}

// forms keeps a cleaned lexical alias only when it names the resolved target:
// cleaning link/.. first could introduce a rule for an unrelated path.
func forms(lists ...[]string) []string {
	var out []string
	for _, list := range lists {
		for _, p := range list {
			resolved := policy.Resolve(p)
			clean := filepath.Clean(p)
			if policy.Resolve(clean) == resolved {
				out = appendNew(out, clean)
			}
			out = appendNew(out, resolved)
		}
	}
	return out
}

// nameRegexes match a path ending in one of names in any letter case, as
// APFS compares names, under every directory: a file made under any write
// root could otherwise be moved in with its directory.
func nameRegexes(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		var b strings.Builder
		b.WriteString("/")
		for _, c := range name {
			if unicode.SimpleFold(c) == c {
				b.WriteString(regexp.QuoteMeta(string(c)))
				continue
			}
			b.WriteString("(" + string(c))
			for f := unicode.SimpleFold(c); f != c; f = unicode.SimpleFold(f) {
				b.WriteString("|" + string(f))
			}
			b.WriteString(")")
		}
		b.WriteString("$")
		out[i] = b.String()
	}
	return out
}

// ancestors returns every directory above paths, excluding the root.
func ancestors(paths []string) []string {
	var out []string
	for _, p := range paths {
		for d := filepath.Dir(p); d != filepath.Dir(d); d = filepath.Dir(d) {
			out = appendNew(out, d)
		}
	}
	return out
}

func appendNew(list []string, items ...string) []string {
	for _, s := range items {
		if !slices.Contains(list, s) {
			list = append(list, s)
		}
	}
	return list
}
