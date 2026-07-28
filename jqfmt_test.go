package jqfmt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checkFormat formats inFile with cfg and compares the result against outFile.
func checkFormat(t *testing.T, cfg Config, inFile, outFile string) {
	t.Helper()
	in, err := os.ReadFile(inFile)
	if err != nil {
		t.Fatalf("read input: %v", err)
	}
	want, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read want: %v", err)
	}
	got, err := Format(string(in), cfg)
	if err != nil {
		t.Fatalf("format: %v", err)
	}
	if string(want) != got {
		t.Errorf("%s:\n want: %q\n got:  %q", inFile, want, got)
	}
}

// operatorNames discovers the operators under test from the fixture files, so a
// new testdata/operator-<name>-{in,out}.jq pair is picked up without editing
// this file.
func operatorNames(t *testing.T) []string {
	t.Helper()
	ins, err := filepath.Glob("testdata/operator-*-in.jq")
	if err != nil {
		t.Fatalf("glob operators: %v", err)
	}
	var ops []string
	for _, in := range ins {
		name := strings.TrimSuffix(filepath.Base(in), "-in.jq")
		ops = append(ops, strings.TrimPrefix(name, "operator-"))
	}
	return ops
}

// functionNames discovers the function fixtures the same way operatorNames does,
// so a new testdata/function-<name>-{in,out}.jq pair is picked up automatically.
func functionNames(t *testing.T) []string {
	t.Helper()
	ins, err := filepath.Glob("testdata/function-*-in.jq")
	if err != nil {
		t.Fatalf("glob functions: %v", err)
	}
	var fns []string
	for _, in := range ins {
		name := strings.TrimSuffix(filepath.Base(in), "-in.jq")
		fns = append(fns, strings.TrimPrefix(name, "function-"))
	}
	return fns
}

func TestArray(t *testing.T) {
	checkFormat(t, Config{Arr: true}, "testdata/array-in.jq", "testdata/array-out.jq")
}

func TestObject(t *testing.T) {
	checkFormat(t, Config{Obj: true}, "testdata/object-in.jq", "testdata/object-out.jq")
}

func TestIf(t *testing.T) {
	checkFormat(t, Config{If: true}, "testdata/if-in.jq", "testdata/if-out.jq")
}

// TestIfNested breaks an if that sits inside a call — elif/else/end must break
// at the branch indent instead of collapsing onto one line.
func TestIfNested(t *testing.T) {
	checkFormat(t, Config{If: true, Ops: []string{"pipe"}},
		"testdata/if-nested-in.jq", "testdata/if-nested-out.jq")
}

// TestObjectKeywordKeys guards the key/value tracking: jq lets keywords stand as
// object keys, and a bare {end:...} / {and:...} key must not be mistaken for the
// if-closer or the operator and get a spurious break.
func TestObjectKeywordKeys(t *testing.T) {
	checkFormat(t, Config{If: true, Ops: []string{"and"}},
		"testdata/object-keyword-keys-in.jq", "testdata/object-keyword-keys-out.jq")
}

func TestFuncDef(t *testing.T) {
	checkFormat(t, Config{}, "testdata/funcdef-in.jq", "testdata/funcdef-out.jq")
}

// TestOperator breaks on one operator at a time, over every operator fixture.
func TestOperator(t *testing.T) {
	for _, op := range operatorNames(t) {
		t.Run(op, func(t *testing.T) {
			checkFormat(t, Config{Ops: []string{op}},
				"testdata/operator-"+op+"-in.jq",
				"testdata/operator-"+op+"-out.jq")
		})
	}
}

// TestFunction breaks the line before a named function call, over every
// function fixture.
func TestFunction(t *testing.T) {
	for _, fn := range functionNames(t) {
		t.Run(fn, func(t *testing.T) {
			checkFormat(t, Config{Funcs: []string{fn}},
				"testdata/function-"+fn+"-in.jq",
				"testdata/function-"+fn+"-out.jq")
		})
	}
}

// TestMulti combines pipe breaking with array breaking.
func TestMulti(t *testing.T) {
	checkFormat(t, Config{Ops: []string{"pipe"}, Arr: true},
		"testdata/multi-1-in.jq", "testdata/multi-1-out.jq")
}

// TestNestedContinuation breaks on an operator inside a construct that an outer
// pipe break has already indented. The continuation lines must stay at the
// enclosing indent, not reset to the left margin.
func TestNestedContinuation(t *testing.T) {
	checkFormat(t, Config{Ops: []string{"pipe", "and"}},
		"testdata/nested-continuation-in.jq", "testdata/nested-continuation-out.jq")
}

// TestTrailingWhitespace turns everything on at once and checks no line is left
// with trailing spaces.
func TestTrailingWhitespace(t *testing.T) {
	checkFormat(t, Config{Arr: true, Obj: true, Ops: operatorNames(t)},
		"testdata/trailing-space-in.jq", "testdata/trailing-space-out.jq")
}
