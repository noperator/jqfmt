package jqfmt

import (
	"fmt"
	"slices"
	"strings"

	"github.com/itchyny/gojq"
)

// Config says which constructs get broken across lines.
type Config struct {
	Ops   []string // operator names to break on: pipe, comma, add, assign, ...
	Funcs []string // function names to break the line before a call to
	Obj   bool     // break object literals, one key per line
	Arr   bool     // break array literals, one element per line
	If    bool     // break if/elif/else/end onto their own lines
	Hang  bool     // reserved; kept so the CLI flag set still compiles
	OneLn bool     // collapse to a single canonical line
}

// cfg exists so the existing test file can assign to it as a package global.
// Format takes its config by argument; this is just here for that compatibility.
var cfg Config

// operatorTable is the one place we spell out jq's binary and update operators:
// the literal symbol and the name used in Config.Ops. The scanner walks it to
// match operators (longest symbol first, so // beats / and //= beats //), and
// the formatter looks up a symbol's config name here. Comma rides along because
// it lexes like an operator, though the formatter treats it specially.
var operatorTable = []struct {
	symbol string
	name   string
}{
	{"//=", "updateAlt"},
	{"==", "eq"},
	{"!=", "ne"},
	{"<=", "le"},
	{">=", "ge"},
	{"//", "alt"},
	{"|=", "modify"},
	{"+=", "updateAdd"},
	{"-=", "updateSub"},
	{"*=", "updateMul"},
	{"/=", "updateDiv"},
	{"%=", "updateMod"},
	{"|", "pipe"},
	{",", "comma"},
	{"+", "add"},
	{"-", "sub"},
	{"*", "mul"},
	{"/", "div"},
	{"%", "mod"},
	{"=", "assign"},
	{"<", "lt"},
	{">", "gt"},
}

// wordOperators are operators spelled as words. The scanner lexes them as plain
// identifiers, so they live apart from operatorTable, but they're valid Config
// names and break like any other operator.
var wordOperators = []string{"and", "or"}

// opName returns the Config name for an operator symbol, or "" if unknown.
func opName(symbol string) string {
	for _, op := range operatorTable {
		if op.symbol == symbol {
			return op.name
		}
	}
	return ""
}

// Format parses jq with gojq, canonicalizes it (gojq's String() gives us one
// predictable starting form), then inserts line breaks per the config. gojq
// owns parsing; the only thing we hand-roll is the scan-and-break pass.
func Format(jqStr string, c Config) (string, error) {
	cfg = c
	query, err := gojq.Parse(jqStr)
	if err != nil {
		return "", fmt.Errorf("could not parse jq: %w", err)
	}
	canonical := query.String()
	if c.OneLn {
		return canonical, nil
	}
	return breakLines(canonical, c), nil
}

// frame tracks one open bracket. broken means we've split its contents across
// lines (a broken array/object), which bumps the indent for what's inside.
type frame struct {
	broken bool
}

// breakLines walks the token stream and rebuilds the source with breaks
// inserted. The rule is: replay each token's canonical leading whitespace,
// except where we decide to break — there we drop the whitespace and start a
// fresh line at the current indent instead.
func breakLines(src string, c Config) string {
	var tokens []token
	for t := range scan(src) {
		if t.kind == tokenEOF {
			break
		}
		tokens = append(tokens, t)
	}

	var out strings.Builder
	var frames []frame
	indent := 0      // current base indent, in 4-space units
	interp := 0      // string-interpolation depth; we never break inside one
	breakNext := -1  // if >= 0, the next token starts a new line at this indent
	prev := tokenEOF // previous token kind, for classifying '['

	for i, t := range tokens {
		// Where does this token go — same line, or a fresh one?
		line := breakNext
		breakNext = -1

		// A broken bracket drops its closer onto its own line at the parent
		// indent (the "]" or "}" lines up under the opener's line).
		if isClose(t.kind) && top(frames).broken {
			indent--
			line = indent
		}

		// if/elif/else/end: with If on, each of elif/else/end starts its own
		// line aligned with the if. Guard on prev != dot so a field named
		// ".end" isn't mistaken for the keyword.
		if c.If && interp == 0 && len(frames) == 0 && prev != tokenDot &&
			t.kind == tokenIdent && isIfCloser(t.text) {
			line = indent
		}

		// Break the line before a call to a named function (Config.Funcs). The
		// prev guards skip the program's first token and field access like .map.
		if interp == 0 && prev != tokenEOF && prev != tokenDot &&
			t.kind == tokenIdent && slices.Contains(c.Funcs, t.text) {
			line = indent
		}

		if line >= 0 {
			out.WriteByte('\n')
			out.WriteString(strings.Repeat("    ", line))
		} else {
			out.WriteString(t.pre)
		}
		out.WriteString(t.text)

		// Inside a string interpolation we track nesting but never break —
		// splitting a string across lines would be surprising, even where jq
		// allows it. So the interpolation's tokens replay verbatim.
		if t.kind == tokenInterpolationStart {
			interp++
			frames = append(frames, frame{})
			prev = t.kind
			continue
		}
		if t.kind == tokenInterpolationEnd {
			interp--
			frames = pop(frames)
			prev = t.kind
			continue
		}
		if interp > 0 {
			prev = t.kind
			continue
		}

		// Update nesting and schedule whatever break should follow this token.
		switch t.kind {
		case tokenLParen:
			frames = append(frames, frame{})
		case tokenLBracket:
			broken := c.Arr && !isIndexBracket(prev) && !emptyPair(tokens, i, tokenRBracket)
			frames = append(frames, frame{broken: broken})
			if broken {
				indent++
				breakNext = indent
			}
		case tokenLBrace:
			broken := c.Obj && !emptyPair(tokens, i, tokenRBrace)
			frames = append(frames, frame{broken: broken})
			if broken {
				indent++
				breakNext = indent
			}
		case tokenRParen, tokenRBracket, tokenRBrace:
			frames = pop(frames)
		case tokenOp:
			breakNext = opBreak(t.text, frames, indent, c)
		case tokenIdent:
			if slices.Contains(wordOperators, t.text) && slices.Contains(c.Ops, t.text) {
				breakNext = indent + spine(frames)
			}
		}

		prev = t.kind
	}
	return out.String()
}

// opBreak reports the indent for the line after a broken operator, or -1 to
// keep the next token on the same line. Comma is special: inside a broken
// array/object it's an element separator (always breaks); otherwise it's the
// comma operator and breaks only when "comma" is configured.
func opBreak(op string, frames []frame, indent int, c Config) int {
	if op == "," {
		if top(frames).broken {
			return indent
		}
		if slices.Contains(c.Ops, "comma") {
			return indent + spine(frames)
		}
		return -1
	}
	if name := opName(op); name != "" && slices.Contains(c.Ops, name) {
		return indent + spine(frames)
	}
	return -1
}

// spine adds one indent level for a top-level operator break and none for a
// nested one. That's the quirk in the fixtures: pipes buried inside a function
// call's arguments break but stay flush left, while the top-level pipe indents
// its right-hand side.
func spine(frames []frame) int {
	if len(frames) == 0 {
		return 1
	}
	return 0
}

// isIndexBracket reports whether a '[' following prev is an index/iterator
// (like flatten[] or .[0]) rather than an array literal. It's an index when it
// comes right after something that produces a value.
func isIndexBracket(prev tokenKind) bool {
	switch prev {
	case tokenIdent, tokenNumber, tokenString, tokenVar,
		tokenRParen, tokenRBracket, tokenInterpolationEnd, tokenDot, tokenQuestion:
		return true
	}
	return false
}

func isClose(k tokenKind) bool { return k == tokenRBracket || k == tokenRBrace }

func isIfCloser(text string) bool {
	return text == "elif" || text == "else" || text == "end"
}

// emptyPair reports whether the bracket opened at i is immediately closed, e.g.
// "{}" or "[]". We don't break an empty pair onto three lines.
func emptyPair(tokens []token, i int, closer tokenKind) bool {
	return i+1 < len(tokens) && tokens[i+1].kind == closer
}

func top(frames []frame) frame {
	if len(frames) == 0 {
		return frame{}
	}
	return frames[len(frames)-1]
}

func pop(frames []frame) []frame {
	if len(frames) == 0 {
		return frames
	}
	return frames[:len(frames)-1]
}

// ValidateConfig normalizes and checks the operator names, same contract as the
// original package so the CLI keeps working.
func ValidateConfig(c Config) (Config, error) {
	// Valid Config.Ops names: every operator symbol's name, plus the word ones.
	valid := append([]string{}, wordOperators...)
	for _, op := range operatorTable {
		valid = append(valid, op.name)
	}
	for i, op := range c.Ops {
		matched := false
		for _, v := range valid {
			if strings.EqualFold(op, v) {
				c.Ops[i] = v
				matched = true
			}
		}
		if !matched {
			return c, fmt.Errorf("invalid operator %q; valid operators: %s",
				op, strings.Join(valid, ", "))
		}
	}
	return c, nil
}
