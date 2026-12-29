package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestMultiLineCellAlignment(t *testing.T) {
	th := theme{on: false}
	tbl := newTable(th,
		column{title: "DATE", align: alignLeft},
		column{title: "AGENT", align: alignLeft},
		column{title: "MODELS", align: alignLeft},
		column{title: "COST", align: alignRight},
	)
	tbl.add(plain("2026-08-25"), plain("- codex"),
		multi([]string{"- aaa", "- bbbbb", "- cc"}, nil), plain("$1.00"))
	var buf bytes.Buffer
	tbl.render(&buf)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("want three model lines between the rules, got:\n%s", buf.String())
	}
	base := strings.Index(lines[2], "- aaa")
	if base < 0 {
		t.Fatalf("missing first model in %q", lines[2])
	}
	for i, want := range []string{"- bbbbb", "- cc"} {
		if got := strings.Index(lines[3+i], want); got != base {
			t.Errorf("%q at col %d, want %d in %q", want, got, base, lines[3+i])
		}
	}
}

func TestBlankStyledCellKeepsWidth(t *testing.T) {
	th := theme{on: false}
	tbl := newTable(th,
		column{title: "A", align: alignLeft},
		column{title: "BBBBBBBB", align: alignLeft},
		column{title: "C", align: alignLeft},
	)
	tbl.add(plain("x"), styled("- filled", th.label), plain("here"))
	tbl.add(plain("y"), styled("", th.label), plain("here"))

	var buf bytes.Buffer
	tbl.render(&buf)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("want two data rows between the rules, got:\n%s", buf.String())
	}
	a, b := strings.Index(lines[2], "here"), strings.Index(lines[3], "here")
	if a < 0 || b < 0 || a != b {
		t.Errorf("column C at %d with a filled cell, %d with a blank one:\n%q\n%q", a, b, lines[2], lines[3])
	}
}
