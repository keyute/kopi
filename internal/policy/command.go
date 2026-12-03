package policy

import (
	"bytes"
	"regexp"
	"strings"
	"unicode"

	shexpand "mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// commandPattern is the text of a `Tool(pattern)` rule on a tool that runs a
// command: `*` is any text, spaces included, a trailing ` *` also matches the
// bare command, and everything else is literal.
type commandPattern struct {
	re *regexp.Regexp
}

func compileCommand(spec string) *commandPattern {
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
	return &commandPattern{re: regexp.MustCompile(b.String())}
}

// script is a command as the rules see it.
type script struct {
	// raw is the command with its whitespace collapsed.
	raw string
	// all is every simple command anywhere in the script, substitutions and
	// subshells included, as its words with literal ones unquoted. Empty when the
	// command does not parse.
	all []string
	// simple is the script's simple commands in order, set only when the script
	// is nothing but plain word lists joined by &&, ||, |, ; or newlines.
	simple []string
}

func parseScript(command string) *script {
	s := &script{raw: strings.Join(strings.Fields(command), " ")}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return s
	}
	printer := syntax.NewPrinter()
	syntax.Walk(file, func(n syntax.Node) bool {
		switch c := n.(type) {
		case *syntax.CallExpr:
			if len(c.Args) > 0 {
				text, _ := callText(printer, c)
				s.all = append(s.all, text)
			}
		case *syntax.DeclClause, *syntax.LetClause:
			var b bytes.Buffer
			_ = printer.Print(&b, c)
			s.all = append(s.all, strings.Join(strings.Fields(b.String()), " "))
		}
		return true
	})
	var simple []string
	for _, st := range file.Stmts {
		if !collectSimple(printer, st, &simple) {
			return s
		}
	}
	s.simple = simple
	return s
}

// collectSimple appends the simple commands of st to out and reports whether st
// is made only of plain word lists joined by &&, || or |. A redirect, an
// assignment, a substitution or expansion in a word, a background or negated
// command and any compound command makes it false.
func collectSimple(p *syntax.Printer, st *syntax.Stmt, out *[]string) bool {
	if st.Background || st.Coprocess || st.Negated || len(st.Redirs) > 0 {
		return false
	}
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		text, literal := callText(p, c)
		if !literal || len(c.Assigns) > 0 || len(c.Args) == 0 {
			return false
		}
		*out = append(*out, text)
		return true
	case *syntax.BinaryCmd:
		if c.Op != syntax.AndStmt && c.Op != syntax.OrStmt && c.Op != syntax.Pipe {
			return false
		}
		return collectSimple(p, c.X, out) && collectSimple(p, c.Y, out)
	}
	return false
}

// callText joins call's words with single spaces, a literal word unquoted and
// any other as written, and reports whether every word is literal. A literal
// word with whitespace in it keeps its quotes as written, so it cannot read as
// several words.
func callText(p *syntax.Printer, call *syntax.CallExpr) (text string, literal bool) {
	words := make([]string, len(call.Args))
	literal = true
	for i, w := range call.Args {
		v, ok := literalWord(w)
		if ok && !strings.ContainsFunc(v, unicode.IsSpace) {
			words[i] = v
			continue
		}
		literal = literal && ok
		var b bytes.Buffer
		_ = p.Print(&b, w)
		words[i] = b.String()
	}
	return strings.Join(words, " "), literal
}

// literalWord returns what the shell makes of w when it is a plain word, with
// no expansion in it: quotes and backslashes removed, nothing else changed.
func literalWord(w *syntax.Word) (string, bool) {
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
		case *syntax.DblQuoted:
			for _, in := range p.Parts {
				if _, ok := in.(*syntax.Lit); !ok {
					return "", false
				}
			}
		default:
			return "", false
		}
	}
	// A nil config expands no tilde and no glob.
	v, err := shexpand.Literal(nil, w)
	return v, err == nil
}

// tightens reports whether the pattern matches the command's text or any
// simple command in it, which is enough for a rule that denies or asks.
func (p *commandPattern) tightens(s *script) bool {
	if p.re.MatchString(s.raw) {
		return true
	}
	for _, c := range s.all {
		if p.re.MatchString(c) {
			return true
		}
	}
	return false
}

// loosens reports whether the script is only plain simple commands and the
// pattern matches every one of them.
func (p *commandPattern) loosens(s *script) bool {
	if len(s.simple) == 0 {
		return false
	}
	for _, c := range s.simple {
		if !p.re.MatchString(c) {
			return false
		}
	}
	return true
}
