package policy

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"unicode"

	shexpand "mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// compileCommand compiles the text of a `Tool(pattern)` rule on a tool that
// runs a command: `*` is any text, spaces included, a trailing ` *` also
// matches the bare command, and everything else is literal.
func compileCommand(spec string) *regexp.Regexp {
	norm := strings.Join(strings.Fields(spec), " ")
	head, bare := strings.CutSuffix(norm, " *")
	var b strings.Builder
	b.WriteString(`(?s)^`)
	for i, part := range strings.Split(head, "*") {
		if i > 0 {
			b.WriteString(`.*`)
		}
		b.WriteString(regexp.QuoteMeta(part))
	}
	if bare {
		b.WriteString(`(?: .*)?`)
	}
	b.WriteString(`$`)
	return regexp.MustCompile(b.String())
}

// script is a command as the rules see it.
type script struct {
	// raw is the command with its whitespace collapsed.
	raw string
	// all is every simple command in the statements that parsed, substitutions
	// and subshells included, as its words with literal ones unquoted.
	all []string
	// plain is set only when the whole command parses and is nothing but plain
	// word lists joined by &&, ||, |, ; or newlines; all is then its simple
	// commands in order.
	plain bool
}

// parseScript reads statements until the first syntax error, as the shell runs
// them: a command before the error is in all, and the script is not plain.
func parseScript(command string) *script {
	s := &script{raw: strings.Join(strings.Fields(command), " "), plain: true}
	var stmts []*syntax.Stmt
	// The parser reads \r as a blank and bash as part of a word, so it is handed
	// a byte the parser also reads as part of a word.
	parsed := strings.NewReader(strings.ReplaceAll(command, "\r", "\x01"))
	for st, err := range syntax.NewParser(syntax.Variant(syntax.LangBash)).StmtsSeq(parsed) {
		if err != nil {
			s.plain = false
			break
		}
		stmts = append(stmts, st)
	}
	// A statement is yielded before the body of a heredoc it starts is read, so
	// it is walked only once parsing has stopped.
	printer := syntax.NewPrinter()
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch c := n.(type) {
			case *syntax.CallExpr:
				if len(c.Args) > 0 {
					s.all = append(s.all, callText(printer, c))
				}
			case *syntax.DeclClause, *syntax.LetClause:
				var b bytes.Buffer
				_ = printer.Print(&b, c)
				s.all = append(s.all, strings.Join(strings.Fields(b.String()), " "))
			}
			return true
		})
		s.plain = s.plain && plain(st)
	}
	return s
}

// plain reports whether st is made only of plain word lists joined by &&, || or
// |. A redirect, an assignment, a substitution or expansion in a word, a
// background or negated command and any compound command makes it false. It
// says how the shell reads the words, not what the command does with them:
// read 'a[$(x)]' is plain.
func plain(st *syntax.Stmt) bool {
	if st.Background || st.Coprocess || st.Negated || len(st.Redirs) > 0 {
		return false
	}
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		if len(c.Assigns) > 0 || len(c.Args) == 0 {
			return false
		}
		// bash starts an assignment at name= and name[ for names the parser does
		// not take: it counts the bytes the locale calls letters.
		if name, _ := literalWord(c.Args[0]); name != "" && strings.ContainsAny(name[1:], "=[") {
			return false
		}
		return !slices.ContainsFunc(c.Args, func(w *syntax.Word) bool {
			_, ok := literalWord(w)
			return !ok
		})
	case *syntax.BinaryCmd:
		return (c.Op == syntax.AndStmt || c.Op == syntax.OrStmt || c.Op == syntax.Pipe) && plain(c.X) && plain(c.Y)
	}
	return false
}

// callText joins call's words with single spaces, a literal word unquoted and
// any other as written. A literal word with whitespace in it keeps its quotes as
// written, so it cannot read as several words.
func callText(p *syntax.Printer, call *syntax.CallExpr) string {
	words := make([]string, len(call.Args))
	for i, w := range call.Args {
		if v, ok := literalWord(w); ok && !strings.ContainsFunc(v, unicode.IsSpace) {
			words[i] = v
			continue
		}
		var b bytes.Buffer
		_ = p.Print(&b, w)
		words[i] = b.String()
	}
	return strings.Join(words, " ")
}

// literalWord returns what the shell makes of w when it is a plain word, with
// no expansion in it: quotes and backslashes removed, nothing else changed. A
// word with a $ outside single quotes is never one: the parser and bash differ
// on where a $ starts an expansion (bash joins it to what follows a
// backslash-newline) and on what $'…' decodes to.
func literalWord(w *syntax.Word) (string, bool) {
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if strings.Contains(p.Value, "$") {
				return "", false
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", false
			}
			for _, in := range p.Parts {
				if lit, ok := in.(*syntax.Lit); !ok || strings.Contains(lit.Value, "$") {
					return "", false
				}
			}
		default:
			return "", false
		}
	}
	// A nil config expands no glob and no ~; ~name reads as that user's home
	// directory, as bash expands it.
	v, err := shexpand.Literal(nil, w)
	return v, err == nil
}

// tightens reports whether re matches the command's text or any simple command
// in it, which is enough for a rule that denies or asks.
func (s *script) tightens(re *regexp.Regexp) bool {
	return re.MatchString(s.raw) || slices.ContainsFunc(s.all, re.MatchString)
}

// loosens reports whether the script is only plain simple commands and match
// accepts every one of them.
func (s *script) loosens(match func(string) bool) bool {
	return s.plain && len(s.all) > 0 && !slices.ContainsFunc(s.all, func(c string) bool { return !match(c) })
}
