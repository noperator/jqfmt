package jqfmt

import (
	"fmt"
	"strings"
)

// This is the lexer using ideas from Rob Pike's "Lexical Scanning in Go" talk,
// applied to jq. The parser is gojq's. All we need is a token
// stream we can walk to decide where to break lines.

// tokenKind labels the lexical category of a token. We only carve out the
// categories the formatter actually reasons about: operators to break on,
// brackets to track nesting, and enough structure to tell an array literal
// (which we may break) from an index bracket like flatten[] (which we never do).
type tokenKind int

const (
	tokenEOF   tokenKind = iota
	tokenIdent           // words: identifiers, keywords, and/or, true/false/null
	tokenNumber
	tokenString
	tokenVar // $foo, $__loc__
	tokenOp  // binary, update, and comma operators
	tokenDot // . or ..
	tokenLParen
	tokenRParen
	tokenLBracket
	tokenRBracket
	tokenLBrace
	tokenRBrace
	tokenColon
	tokenSemicolon
	tokenQuestion
	tokenInterpolationStart // the "\(" that opens a string interpolation
	tokenInterpolationEnd   // the ")" that closes one
)

// token is one lexeme: its kind, its text, and the whitespace that preceded it.
// Carrying that leading whitespace lets the formatter reproduce gojq's canonical
// spacing byte-for-byte wherever it doesn't break a line — it just replays
// pre + text.
type token struct {
	kind tokenKind
	text string
	pre  string
}

// String renders a token for debugging: its quoted text, or "EOF" at the end.
func (t token) String() string {
	if t.kind == tokenEOF {
		return "EOF"
	}
	return fmt.Sprintf("%q", t.text)
}

type scanner struct {
	input  string
	start  int    // start of the in-progress token
	pos    int    // current scan offset
	pre    string // whitespace preceding the in-progress token
	tokens chan token

	// interpolation is a stack of open string interpolations. A jq string can embed
	// expressions with \( ... ), those expressions can hold more strings, and
	// those can interpolate again — so nesting needs a stack. Each
	// entry counts the plain parens open inside that interpolation, which is how
	// we tell an inner ")" apart from the one that closes the interpolation.
	interpolation []int
}

// scanState is a step in the scan. Each step consumes some input, emits at most
// one token, and returns the step to run next — or nil to stop. This is the
// state-function-plus-channel shape from the talk, and the goroutine behind it
// is where "concurrent scanning" comes from.
type scanState func(*scanner) scanState

// scan lexes input on its own goroutine and hands back the token channel. The
// channel closes right after the EOF token.
func scan(input string) chan token {
	s := &scanner{input: input, tokens: make(chan token)}
	go s.run()
	return s.tokens
}

func (s *scanner) run() {
	for step := scanToken; step != nil; {
		step = step(s)
	}
	close(s.tokens)
}

func (s *scanner) emit(kind tokenKind) {
	s.tokens <- token{kind: kind, text: s.input[s.start:s.pos], pre: s.pre}
	s.start = s.pos
	s.pre = "" // consumed; the next token has no leading space unless we skip some
}

// at returns the byte at index i, or 0 past the end. Byte-level scanning is
// fine here: every structural character in jq is ASCII, and the bytes inside a
// string literal are copied through untouched.
func (s *scanner) at(i int) byte {
	if i >= len(s.input) {
		return 0
	}
	return s.input[i]
}

// scanToken is the entry step: skip whitespace (remembering it), then dispatch
// on the next byte to the step that knows how to read that kind of token.
func scanToken(s *scanner) scanState {
	ws := s.pos
	for s.pos < len(s.input) && isSpace(s.input[s.pos]) {
		s.pos++
	}
	s.pre = s.input[ws:s.pos]
	s.start = s.pos

	if s.pos >= len(s.input) {
		s.emit(tokenEOF)
		return nil
	}

	c := s.input[s.pos]

	// Inside an interpolation, keep an eye on parens: a ")" either closes a
	// nested group or ends the interpolation and drops us back into the string.
	if len(s.interpolation) > 0 && (c == '(' || c == ')') {
		last := len(s.interpolation) - 1
		s.pos++
		if c == '(' {
			s.emit(tokenLParen)
			s.interpolation[last]++
			return scanToken
		}
		if s.interpolation[last] > 0 {
			s.emit(tokenRParen)
			s.interpolation[last]--
			return scanToken
		}
		s.emit(tokenInterpolationEnd)
		s.interpolation = s.interpolation[:last]
		return scanStringChunk // resume the string that wrapped this interpolation
	}

	switch {
	case c == '"':
		return scanString
	case c == '$':
		return scanVar
	case c == '@': // @base64, @csv, ... @protocd like functions
		return scanWord
	case isDigit(c):
		return scanNumber
	case c == '.' && isDigit(s.at(s.pos+1)):
		return scanNumber
	case isWordStart(c):
		return scanWord
	}
	return scanSymbol
}

// scanString starts a string literal: consume the opening quote, then read the
// first literal chunk.
func scanString(s *scanner) scanState {
	s.pos++ // opening quote, part of the first chunk's text
	return scanStringChunk
}

// scanStringChunk reads a run of literal string bytes from the current position
// until the string ends at a closing quote, or an interpolation begins at \(.
// It's re-entered after each interpolation closes, so one string emits a chunk,
// then the interpolation's tokens, then the next chunk, and so on. A jq escape
// like \" or \\ is stepped over so a quote inside it doesn't look like the end.
func scanStringChunk(s *scanner) scanState {
	for s.pos < len(s.input) {
		switch s.input[s.pos] {
		case '\\':
			if s.at(s.pos+1) == '(' { // start of interpolation
				s.emit(tokenString)             // literal collected so far
				s.pos += 2                      // consume \(
				s.emit(tokenInterpolationStart) // text is "\("
				s.interpolation = append(s.interpolation, 0)
				return scanToken
			}
			s.pos += 2 // ordinary escape: skip it and what it escapes
			continue
		case '"':
			s.pos++ // closing quote, part of this chunk's text
			s.emit(tokenString)
			return scanToken
		}
		s.pos++
	}
	s.emit(tokenString) // unterminated — emit what we have and move on
	return scanToken
}

func scanVar(s *scanner) scanState {
	s.pos++ // $
	for s.pos < len(s.input) && isWordPart(s.input[s.pos]) {
		s.pos++
	}
	s.emit(tokenVar)
	return scanToken
}

func scanWord(s *scanner) scanState {
	if s.input[s.pos] == '@' {
		s.pos++
	}
	for s.pos < len(s.input) && isWordPart(s.input[s.pos]) {
		s.pos++
	}
	s.emit(tokenIdent)
	return scanToken
}

func scanNumber(s *scanner) scanState {
	for s.pos < len(s.input) && isNumberPart(s.input[s.pos]) {
		s.pos++
	}
	s.emit(tokenNumber)
	return scanToken
}

func scanSymbol(s *scanner) scanState {
	rest := s.input[s.pos:]
	for _, op := range operatorTable {
		if strings.HasPrefix(rest, op.symbol) {
			s.pos += len(op.symbol)
			s.emit(tokenOp)
			return scanToken
		}
	}

	c := s.input[s.pos]
	s.pos++
	switch c {
	case '.':
		if s.at(s.pos) == '.' { // recurse ".."
			s.pos++
		}
		s.emit(tokenDot)
	case '(':
		s.emit(tokenLParen)
	case ')':
		s.emit(tokenRParen)
	case '[':
		s.emit(tokenLBracket)
	case ']':
		s.emit(tokenRBracket)
	case '{':
		s.emit(tokenLBrace)
	case '}':
		s.emit(tokenRBrace)
	case ':':
		s.emit(tokenColon)
	case ';':
		s.emit(tokenSemicolon)
	case '?':
		s.emit(tokenQuestion)
	default:
		// Some byte we didn't plan for. Emit it as a word so we never silently
		// drop input; canonical jq shouldn't get us here.
		s.emit(tokenIdent)
	}
	return scanToken
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isWordStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
func isWordPart(c byte) bool   { return isWordStart(c) || isDigit(c) }
func isNumberPart(c byte) bool { return isDigit(c) || c == '.' || c == 'e' || c == 'E' }
