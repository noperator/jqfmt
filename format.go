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
	formatted := breakLines(canonical, c)
	// breakLines only inserts whitespace, so the result must parse back to the
	// same canonical form. If it doesn't, we dropped or garbled a token — fail
	// loudly instead of emitting jq that means something else.
	check, err := gojq.Parse(formatted)
	if err != nil {
		return "", fmt.Errorf("formatting produced invalid jq: %w", err)
	}
	if check.String() != canonical {
		return "", fmt.Errorf("formatting changed the query: %q became %q", canonical, check.String())
	}
	return formatted, nil
}

// A group is one open bracket, brace, paren, or the implicit root. broken means
// its contents are split across lines, which is what an indent level is: the
// current indent is just how many open groups are broken. A group breaks either
// because it's a broken array/object literal or because we broke an operator
// inside it. container marks the literal kind, whose closer drops onto its own
// line; an operator break leaves the closer attached.
type group struct {
	broken    bool
	container bool
	object    bool // a {...} literal, whose bare idents can be keys, not keywords
	key       bool // inside an object, currently at a key slot (before its ':')
}

// depth is the current indent, in 4-space units: the number of open groups that
// have been broken. No line history, no per-group origin — indent is a pure
// function of which enclosing groups are currently split across lines.
func depth(stack []group) int {
	n := 0
	for _, g := range stack {
		if g.broken {
			n++
		}
	}
	return n
}

// atObjectKey reports whether the next ident sits in an object's key slot, where
// jq lets keywords (else, end, and, or, ...) stand as plain keys. The break
// rules below consult this so they treat those words as keywords only when they
// actually are — the state machine already knows we're at a key, so there's no
// need to peek at the token after it.
func atObjectKey(stack []group) bool {
	g := top(stack)
	return g.object && g.key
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
	stack := []group{{}} // root group, so top-level operators have a group to break
	interp := 0          // string-interpolation depth; we never break inside one
	breakNext := -1      // if >= 0, the next token starts a new line at this indent
	prev := tokenEOF     // previous token kind, for classifying '['

	for i, t := range tokens {
		// Where does this token go — same line, or a fresh one?
		line := breakNext
		breakNext = -1

		// A broken literal drops its closer onto its own line at the parent
		// indent (the "]" or "}" lines up under the opener). An operator-broken
		// group is not a container, so its ")" stays attached to the last operand.
		if isClose(t.kind) && top(stack).container {
			line = depth(stack) - 1
		}

		// if/elif/else/end: with If on, each of elif/else/end starts its own
		// line at the current indent, so it lines up with the branch bodies —
		// whether the if is at the top level or nested inside a call like
		// select(...). prev != dot skips a field named ".end"; !atObjectKey
		// skips a keyword-named key like {end: ...}.
		if c.If && interp == 0 && prev != tokenDot && !atObjectKey(stack) &&
			t.kind == tokenIdent && isIfCloser(t.text) {
			line = depth(stack)
		}

		// Break the line before a call to a named function (Config.Funcs). The
		// prev guards skip the program's first token and field access like .map;
		// !atObjectKey skips a key like {map: ...}.
		if interp == 0 && prev != tokenEOF && prev != tokenDot && !atObjectKey(stack) &&
			t.kind == tokenIdent && slices.Contains(c.Funcs, t.text) {
			line = depth(stack)
		}

		// Word operators (and/or) break *before* the operator, so it leads its
		// line the way a person writes a boolean chain:
		//     .a
		//         and .b
		// The first break marks the enclosing group broken (bumping the indent);
		// siblings share it, so the chain stays flat. prev != dot guards a field
		// named ".and"; !atObjectKey guards a key like {and: ...}. Symbol
		// operators (pipe, comma, ...) trail instead, handled after they emit.
		if interp == 0 && prev != tokenDot && !atObjectKey(stack) &&
			t.kind == tokenIdent && slices.Contains(wordOperators, t.text) &&
			slices.Contains(c.Ops, t.text) {
			stack[len(stack)-1].broken = true
			line = depth(stack)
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
			stack = append(stack, group{})
			prev = t.kind
			continue
		}
		if t.kind == tokenInterpolationEnd {
			interp--
			stack = pop(stack)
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
			stack = append(stack, group{})
		case tokenLBracket:
			broken := c.Arr && !isIndexBracket(prev) && !emptyPair(tokens, i, tokenRBracket)
			stack = append(stack, group{broken: broken, container: broken})
			if broken {
				breakNext = depth(stack)
			}
		case tokenLBrace:
			broken := c.Obj && !emptyPair(tokens, i, tokenRBrace)
			stack = append(stack, group{broken: broken, container: broken, object: true, key: true})
			if broken {
				breakNext = depth(stack)
			}
		case tokenColon:
			// past the ':' we're in the value slot; keywords there are keywords
			if top(stack).object {
				stack[len(stack)-1].key = false
			}
		case tokenRParen, tokenRBracket, tokenRBrace:
			stack = pop(stack)
		case tokenOp:
			breakNext = opBreak(t.text, stack, c)
			// a ',' between an object's pairs returns us to a key slot
			if t.text == "," && top(stack).object {
				stack[len(stack)-1].key = true
			}
		}

		prev = t.kind
	}
	return out.String()
}

// opBreak reports the indent for the line after an operator, or -1 to keep the
// next token on the same line. Comma is special: inside a broken array/object
// it's an element separator (always breaks); otherwise it's the comma operator
// and breaks only when "comma" is configured.
func opBreak(op string, stack []group, c Config) int {
	if op == "," {
		if top(stack).container {
			return depth(stack)
		}
		if slices.Contains(c.Ops, "comma") {
			return breakOp(stack)
		}
		return -1
	}
	if name := opName(op); name != "" && slices.Contains(c.Ops, name) {
		return breakOp(stack)
	}
	return -1
}

// breakOp marks the enclosing group broken and returns the indent for the
// operator's continuation lines. The first break at a level bumps the indent;
// every sibling operator at that level then sees the group already broken and
// shares the same indent — which is why a pipe chain stays flat instead of
// stair-stepping.
func breakOp(stack []group) int {
	stack[len(stack)-1].broken = true
	return depth(stack)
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

func top(stack []group) group {
	if len(stack) == 0 {
		return group{}
	}
	return stack[len(stack)-1]
}

func pop(stack []group) []group {
	if len(stack) == 0 {
		return stack
	}
	return stack[:len(stack)-1]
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
