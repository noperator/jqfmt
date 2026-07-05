// Command jqfmt formats a jq program. It reads from a file (-f) or stdin and
// writes the formatted result to stdout.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/noperator/jqfmt"
)

func main() {
	ops := flag.String("op", "", "comma-separated operators to break on (pipe,comma,add,...)")
	funcs := flag.String("fn", "", "comma-separated function names to break the line before")
	obj := flag.Bool("ob", false, "break object literals, one key per line")
	arr := flag.Bool("ar", false, "break array literals, one element per line")
	ifBrk := flag.Bool("if", false, "break if/elif/else/end onto their own lines")
	oneLn := flag.Bool("o", false, "collapse to a single canonical line")
	file := flag.String("f", "", "read jq from this file instead of stdin")
	flag.Parse()

	cfg, err := jqfmt.ValidateConfig(jqfmt.Config{
		Ops:   splitList(*ops),
		Funcs: splitList(*funcs),
		Obj:   *obj,
		Arr:   *arr,
		If:    *ifBrk,
		OneLn: *oneLn,
	})
	fail("invalid config", err)

	src, err := read(*file)
	fail("could not read input", err)

	out, err := jqfmt.Format(src, cfg)
	fail("could not format jq", err)

	fmt.Print(out)
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func read(file string) (string, error) {
	if file == "" {
		b, err := io.ReadAll(os.Stdin)
		return string(b), err
	}
	b, err := os.ReadFile(file)
	return string(b), err
}

func fail(msg string, err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", msg, err)
		os.Exit(1)
	}
}
