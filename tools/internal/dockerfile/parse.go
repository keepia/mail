// Package dockerfile adapts BuildKit's parser for the repository's build tools.
// Source bytes are retained only for bounded, separate layout analysis.
package dockerfile

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/moby/buildkit/frontend/dockerfile/shell"
)

// File contains the authoritative AST and the original physical line offsets.
type File struct {
	*parser.Result
	source        []byte
	offsets       []int
	layout        work
	layoutBlocked bool
}

// Parse parses the original bytes once. Partial ASTs on errors are never used.
func Parse(src []byte) (*File, error) {
	result, err := parser.Parse(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	offsets := []int{0}
	for i, b := range src {
		if b == '\n' {
			offsets = append(offsets, i+1)
		}
	}
	if offsets[len(offsets)-1] != len(src) {
		offsets = append(offsets, len(src))
	}
	return &File{Result: result, source: src, offsets: offsets}, nil
}

// Syntax returns the complete frontend directive, not just its image word.
func Syntax(src []byte) (command string, line int, found bool) {
	_, command, loc, found := parser.ParseDirective("syntax", src)
	line = 1
	if len(loc) > 0 {
		line = loc[0].Start.Line
	}
	return command, line, found
}

// EscapeLine gives the directive location where available; indented directives
// understood only by Parse are reported at the file's first line.
func (f *File) EscapeLine() int {
	_, _, loc, _ := parser.ParseDirective("escape", f.source)
	if len(loc) > 0 {
		return loc[0].Start.Line
	}
	return 1
}

// Args returns the AST argument chain (already decoded for JSON forms).
func Args(n *parser.Node) []string {
	var args []string
	for p := n.Next; p != nil; p = p.Next {
		args = append(args, p.Value)
	}
	return args
}

// HasHeredoc also examines ONBUILD's nested instruction.
func HasHeredoc(n *parser.Node) bool {
	if len(n.Heredocs) > 0 {
		return true
	}
	for _, c := range n.Children {
		if HasHeredoc(c) {
			return true
		}
	}
	if n.Next != nil {
		return HasHeredoc(n.Next)
	}
	return false
}

// RawWords preserves lexical quotes and escapes for exact RUN exceptions.
// It never uses the host environment or runs a shell.
func (f *File) RawWords(command string) ([]string, error) {
	lex := shell.NewLex(f.EscapeToken)
	lex.SkipUnsetEnv, lex.RawQuotes, lex.RawEscapes = true, true, true
	return lex.ProcessWords(command, shell.EnvsFromSlice(nil))
}

// Sources decodes shell ADD arguments independently, as BuildKit's frontend
// does. Variable-bearing sources are refused before any expansion.
func (f *File) Sources(n *parser.Node) ([]string, error) {
	args := Args(n)
	if !n.Attributes["json"] && len(args) > 0 && strings.HasPrefix(args[0], "[") {
		return nil, fmt.Errorf("ADD JSON-looking source did not parse as JSON")
	}
	for i, arg := range args {
		if i < len(args)-1 && strings.Contains(arg, "$") {
			return nil, fmt.Errorf("ADD source %q uses a variable; write the source literally", arg)
		}
		if !n.Attributes["json"] {
			lex := shell.NewLex(f.EscapeToken)
			lex.SkipUnsetEnv = true
			decoded, _, err := lex.ProcessWord(arg, shell.EnvsFromSlice(nil))
			if err != nil {
				return nil, fmt.Errorf("ADD source does not parse: %w", err)
			}
			args[i] = decoded
		}
	}
	return args, nil
}

const (
	nodeCalls = 64
	nodeBytes = 256 * 1024
	fileCalls = 256
	fileBytes = 1024 * 1024
)

type work struct{ calls, bytes int }

// admit checks remaining allowances before parsing or allocating a prefix.
func (w *work) admit(node *work, size int) bool {
	if node.calls >= nodeCalls || w.calls >= fileCalls || size > nodeBytes-node.bytes || size > fileBytes-w.bytes {
		return false
	}
	node.calls++
	node.bytes += size
	w.calls++
	w.bytes += size
	return true
}

// LayoutWork reports actual optional Parse attempts and their input bytes,
// including unsuccessful attempts. The authoritative full Parse is separate.
func (f *File) LayoutWork() (calls, inputBytes int) { return f.layout.calls, f.layout.bytes }

// FlagsContinue compares the first complete keyword prefix's AST flag count
// with the complete node. Split words remain a semantic concern. Budgets bound
// only this optional layout work; callers always continue full AST checks.
func (f *File) FlagsContinue(n *parser.Node) (bool, error) {
	if n.StartLine == n.EndLine || HasHeredoc(n) {
		return false, nil
	}
	var used work
	start := f.offsets[n.StartLine-1]
	for end := n.StartLine; end <= n.EndLine; end++ {
		stop := f.offsets[end]
		if f.layoutBlocked || !f.layout.admit(&used, stop-start) {
			if f.layout.calls >= fileCalls || stop-start > fileBytes-f.layout.bytes {
				f.layoutBlocked = true
			}
			return false, fmt.Errorf("layout analysis budget exceeded")
		}
		prefix, err := parser.Parse(bytes.NewReader(f.source[start:stop]))
		if err != nil {
			return true, fmt.Errorf("layout analysis cannot parse prefix: %w", err)
		}
		for _, first := range prefix.AST.Children {
			if first.Value == n.Value && first.Value != "" {
				return len(first.Flags) < len(n.Flags), nil
			}
		}
	}
	return true, fmt.Errorf("layout analysis cannot locate instruction keyword")
}
