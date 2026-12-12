package test_test

import (
	"cmp"
	"os"
	"path/filepath"
	"testing"

	goversion "github.com/hashicorp/go-version"

	"github.com/mgechev/revive/internal/fix"
	"github.com/mgechev/revive/lint"
	"github.com/mgechev/revive/rule"
)

// lintSource returns the failures of the rule in a file with the given name and content, which need not be on disk.
func lintSource(t *testing.T, name, src string, r lint.Rule, goVersion *goversion.Version) []lint.Failure {
	t.Helper()

	linter := lint.New(func(string) ([]byte, error) { return []byte(src), nil }, 0)
	found, err := linter.Lint([][]string{{name}}, []lint.Rule{r}, lint.Config{IgnoreGeneratedHeader: true, GoVersion: goVersion})
	if err != nil {
		t.Fatal(err)
	}
	var failures []lint.Failure
	for failure := range found {
		failures = append(failures, failure)
	}
	return failures
}

// TestFix checks the fixes of the rules. A case without want has failures but no fix.
func TestFix(t *testing.T) {
	tests := []struct {
		name      string
		rule      lint.Rule
		goVersion *goversion.Version // Go 1.22 if not set
		src       string
		want      string
	}{
		{
			name: "atomic",
			rule: &rule.AtomicRule{},
			src: `package p

import "sync/atomic"

func f(x int32, p *int32) {
	x = atomic.AddInt32(&x, 1) // c
	if *p = atomic.AddInt32(p, -1); *p == 0 {
		g()
	}
}
`,
			want: `package p

import "sync/atomic"

func f(x int32, p *int32) {
	atomic.AddInt32(&x, 1) // c
	if atomic.AddInt32(p, -1); *p == 0 {
		g()
	}
}
`,
		},
		{
			name: "atomic: the assignment does more",
			rule: &rule.AtomicRule{},
			src: `package p

import "sync/atomic"

func f(x, y int32) {
	x += atomic.AddInt32(&x, 1)
	x, y = atomic.AddInt32(&x, 1), 2
}
`,
		},
		{
			name: "atomic: another package with the same name",
			rule: &rule.AtomicRule{},
			src: `package p

import "example.com/atomic"

func f(x int32) {
	x = atomic.AddInt32(&x, 1)
}
`,
		},
		{
			name: "comment-spacings",
			rule: &rule.CommentSpacingsRule{},
			src:  "package p\n\n//TODO: prose\nvar a int //x := f(1)\n",
			want: "package p\n\n// TODO: prose\nvar a int // x := f(1)\n",
		},
		{
			name: "comment-spacings: commented-out block",
			rule: &rule.CommentSpacingsRule{},
			src:  "package p\n\n//var f = g(func() {\n//\treturn\n//})\n//}\n",
			want: "package p\n\n// var f = g(func() {\n//\treturn\n// })\n// }\n",
		},
		{
			name: "comment-spacings: comments that tools may read",
			rule: &rule.CommentSpacingsRule{},
			src: "//usr/bin/env go run \"$0\"; exit\n\npackage p\n\n//nolint\n//nolint // reason\n//sys\tf() = g\n" +
				"//go-sumtype:decl T\n//+k8s:deepcopy-gen=true\n//#include <a.h>\n//======\n/*line a.go:1*/\n",
		},
		{
			name: "empty-lines",
			rule: &rule.EmptyLinesRule{},
			src:  "package p\n\nfunc f() {\n\n\n\tg() // c\n\n\tg()\n\n}\n",
			want: "package p\n\nfunc f() {\n\tg() // c\n\n\tg()\n}\n",
		},
		{
			name: "empty-lines: CRLF and comments",
			rule: &rule.EmptyLinesRule{},
			src:  "package p\r\n\r\nfunc f() { // c\r\n\r\n\t// d\r\n\tg()\r\n\t// e\r\n\r\n}\r\n",
			want: "package p\r\n\r\nfunc f() { // c\r\n\t// d\r\n\tg()\r\n\t// e\r\n}\r\n",
		},
		{
			name: "increment-decrement",
			rule: &rule.IncrementDecrementRule{},
			src:  "package p\n\nfunc f(p *int) {\n\tfor i := 0; i < 3; i += 1 {\n\t\t*p -= 1 // c\n\t}\n}\n",
			want: "package p\n\nfunc f(p *int) {\n\tfor i := 0; i < 3; i++ {\n\t\t*p-- // c\n\t}\n}\n",
		},
		{
			name: "indent-error-flow",
			rule: &rule.IndentErrorFlowRule{},
			src: `package p

func f(a, b int) string {
	if a > b {
		return "a"
	} else if a == b {
		return "="
	} else { // c
		s := g()

		// d
		s += ` + "`\n\t\tkept\n`" + `
		return s
		// e
	}
}
`,
			want: `package p

func f(a, b int) string {
	if a > b {
		return "a"
	} else if a == b {
		return "="
	}

	// c
	s := g()

	// d
	s += ` + "`\n\t\tkept\n`" + `
	return s
	// e
}
`,
		},
		{
			name: "indent-error-flow: variable of the if, name in use, and goto over a declaration",
			rule: &rule.IndentErrorFlowRule{},
			src: `package p

func variableOfIf() error {
	if x, err := g(); err != nil {
		return err
	} else {
		h(x)
	}
	return nil
}

func sameName(err error) error {
	if h(1) {
		return nil
	} else {
		err := h(2)
		h(err)
	}
	return err
}

func jump(a int) {
	if a == 1 {
		goto end
	}
	if a == 2 {
		return
	} else {
		x := 1
		h(x)
	}
end:
}
`,
		},
		{
			name: "range",
			rule: &rule.RangeRule{},
			src:  "package p\n\nfunc f(s []int) {\n\tfor i, _ := range s {\n\t\tg(i)\n\t}\n\tfor _, _ = range s {\n\t}\n}\n",
			want: "package p\n\nfunc f(s []int) {\n\tfor i := range s {\n\t\tg(i)\n\t}\n\tfor _ = range s {\n\t}\n}\n",
		},
		{
			name: "redundant-build-tag",
			rule: &rule.RedundantBuildTagRule{},
			src:  "//go:build tag\n// +build tag\n\npackage p\n",
			want: "//go:build tag\n\npackage p\n",
		},
		{
			name: "redundant-build-tag: several lines",
			rule: &rule.RedundantBuildTagRule{},
			src:  "//go:build (a || b) && c\n// +build a b\n// +build c\n\n// Package p is a package.\npackage p\n",
			want: "//go:build (a || b) && c\n\n// Package p is a package.\npackage p\n",
		},
		{
			name:      "redundant-build-tag: older Go versions need the line",
			rule:      &rule.RedundantBuildTagRule{},
			goVersion: lint.Go115,
			src:       "//go:build tag\n// +build tag\n\npackage p\n",
		},
		{
			name: "redundant-build-tag: the constraint also sets the language version",
			rule: &rule.RedundantBuildTagRule{},
			src:  "//go:build go1.21\n\npackage p\n",
		},
		{
			name: "superfluous-else",
			rule: &rule.SuperfluousElseRule{},
			src: `package p

import "log"

func f(s []int) {
	for _, v := range s {
		if v := g(v); v < 0 {
			continue
		} else {
			h()
		}
	}
	if len(s) == 0 {
		log.Fatal("empty")
	} else {
	}
}
`,
			want: `package p

import "log"

func f(s []int) {
	for _, v := range s {
		if v := g(v); v < 0 {
			continue
		}

		h()
	}
	if len(s) == 0 {
		log.Fatal("empty")
	}
}
`,
		},
		{
			name: "superfluous-else: a logger that may return",
			rule: &rule.SuperfluousElseRule{},
			src: `package p

import "example.com/log"

func f(a bool) {
	if a {
		log.Fatal("a")
	} else {
		h()
	}
}
`,
		},
		{
			name: "unnecessary-format",
			rule: &rule.UnnecessaryFormatRule{},
			src:  "package p\n\nimport (\n\t\"fmt\"\n\t\"log\"\n)\n\nfunc f() {\n\tfmt.Printf(\"a\\n\")\n\tlog.Fatalf(\"b\")\n}\n",
			want: "package p\n\nimport (\n\t\"fmt\"\n\t\"log\"\n)\n\nfunc f() {\n\tfmt.Print(\"a\\n\")\n\tlog.Fatal(\"b\")\n}\n",
		},
		{
			name: "unnecessary-format: no twin in the package, extra argument, or possibly none on the type",
			rule: &rule.UnnecessaryFormatRule{},
			src: "package p\n\nimport (\n\t\"fmt\"\n\n\tlog \"example.com/log\"\n)\n\nfunc f(t T) error {\n" +
				"\tfmt.Printf(\"a\", 1)\n\tlog.Printf(\"b\")\n\tt.Errorf(\"c\")\n\treturn fmt.Errorf(\"d\")\n}\n",
		},
		{
			name: "unnecessary-stmt",
			rule: &rule.UnnecessaryStmtRule{},
			src:  "package p\n\nfunc f(i int) {\n\tswitch i {\n\tcase 1:\n\t\t// nothing to do\n\t\tbreak\n\tcase 2:\n\t\tg()\n\t\tbreak\n\t}\n\n\treturn\n}\n",
			want: "package p\n\nfunc f(i int) {\n\tswitch i {\n\tcase 1:\n\t\t// nothing to do\n\tcase 2:\n\t\tg()\n\t}\n}\n",
		},
		{
			name: "unnecessary-stmt: break in a loop, and commented return",
			rule: &rule.UnnecessaryStmtRule{},
			src:  "package p\n\nfunc f(i int) {\n\tfor {\n\t\tswitch i {\n\t\tcase 1:\n\t\t\tbreak\n\t\tcase 2:\n\t\t}\n\t}\n\treturn // c\n}\n",
		},
		{
			name: "unnecessary-stmt: function on one line",
			rule: &rule.UnnecessaryStmtRule{},
			src:  "package p\n\nfunc f() { g(); return }\n",
			want: "package p\n\nfunc f() { g() }\n",
		},
		{
			name: "unnecessary-stmt: semicolon after the statement",
			rule: &rule.UnnecessaryStmtRule{},
			src:  "package p\n\nfunc f(i int) {\n\tswitch i {\n\tcase 1:\n\t\tbreak;\n\tcase 2: g(); break; case 3:\n\t}\n\t// c\n\treturn;\n}\n",
			want: "package p\n\nfunc f(i int) {\n\tswitch i {\n\tcase 1:\n\tcase 2: g(); case 3:\n\t}\n\t// c\n}\n",
		},
		{
			name: "unnecessary-stmt: code after the statement would become a comment",
			rule: &rule.UnnecessaryStmtRule{},
			src:  "package p\n\nfunc f(i int) {\n\tswitch i {\n\tcase 1: // c\n\t\tbreak; case 2: g()\n\t}\n\tg() // c\n\treturn }\n",
		},
		{
			name: "use-any",
			rule: &rule.UseAnyRule{},
			src:  "package p\n\nfunc f[T interface{}](m map[string]interface{}, a ...interface{}) {}\n",
			want: "package p\n\nfunc f[T any](m map[string]any, a ...any) {}\n",
		},
		{
			name: "use-any: comment in the type",
			rule: &rule.UseAnyRule{},
			src:  "package p\n\ntype T interface {\n\t// TODO: add the methods\n}\n",
		},
		{
			name: "use-any: any is a function of the package",
			rule: &rule.UseAnyRule{},
			src:  "package p\n\nvar a interface{}\n\nfunc any(s []string) bool { return len(s) > 0 }\n",
		},
		{
			name: "use-any: any is an imported package",
			rule: &rule.UseAnyRule{},
			src:  "package p\n\nimport \"github.com/golang/protobuf/ptypes/any\"\n\nfunc f(m map[string]interface{}) *any.Any { return nil }\n",
		},
		{
			name: "use-any: any is a local variable",
			rule: &rule.UseAnyRule{},
			src:  "package p\n\nfunc f() {\n\tany := false\n\tvar a interface{} = any\n\tg(a)\n}\n",
		},
		{
			name: "useless-break",
			rule: &rule.UselessBreak{},
			src:  "package p\n\nfunc f(c chan int) {\n\tselect {\n\tcase <-c:\n\t\tg()\n\t\tbreak\n\tdefault:\n\t\tbreak\n\t}\n}\n",
			want: "package p\n\nfunc f(c chan int) {\n\tselect {\n\tcase <-c:\n\t\tg()\n\tdefault:\n\t}\n}\n",
		},
		{
			name: "useless-break: in a loop, after an inner one",
			rule: &rule.UselessBreak{},
			src:  "package p\n\nfunc f(i int) {\n\tfor {\n\t\tfor range 3 {\n\t\t}\n\t\tswitch i {\n\t\tcase 1:\n\t\t\tbreak\n\t\t}\n\t}\n}\n",
		},
		{
			name: "useless-break: function literal in a loop",
			rule: &rule.UselessBreak{},
			src:  "package p\n\nfunc f(c chan int) {\n\tfor {\n\t\tgo func() {\n\t\t\tselect {\n\t\t\tcase <-c:\n\t\t\t\tbreak\n\t\t\t}\n\t\t}()\n\t}\n}\n",
			want: "package p\n\nfunc f(c chan int) {\n\tfor {\n\t\tgo func() {\n\t\t\tselect {\n\t\t\tcase <-c:\n\t\t\t}\n\t\t}()\n\t}\n}\n",
		},
		{
			name: "var-declaration",
			rule: &rule.VarDeclarationsRule{},
			src:  "package p\n\nvar (\n\ta   int    = 0\n\tbcd string = \"\" // c\n\te   *int   = nil\n)\n",
			want: "package p\n\nvar (\n\ta   int\n\tbcd string // c\n\te   *int\n)\n",
		},
		{
			name: "var-declaration: zero value in an interface, and redundant type",
			rule: &rule.VarDeclarationsRule{},
			src:  "package p\n\ntype T interface{}\n\nvar a T = 0\n\nvar b int = 1\n",
		},
		{
			name: "generated file",
			rule: &rule.UseAnyRule{},
			src:  "// Code generated by g. DO NOT EDIT.\n\npackage p\n\nvar a interface{}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configureRule(t, tt.rule, nil)
			failures := lintSource(t, "p.go", tt.src, tt.rule, cmp.Or(tt.goVersion, lint.Go122))
			if len(failures) == 0 {
				t.Fatal("got no failures")
			}
			var fixes []lint.Fix
			for _, failure := range failures {
				if failure.Fix != nil {
					fixes = append(fixes, *failure.Fix)
				}
			}

			got, err := fix.Source([]byte(tt.src), fixes)
			if err != nil {
				t.Fatal(err)
			}
			if want := cmp.Or(tt.want, tt.src); string(got) != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestFixUseAnyDeclaredInUnlintedFile(t *testing.T) {
	const src = "package p\n\nvar a interface{}\n"
	for name, tt := range map[string]struct {
		sibling string
		wantFix bool
	}{
		"function":              {sibling: "package p\n\nfunc any(s []string) bool { return len(s) > 0 }\n"},
		"variable in a group":   {sibling: "package p\n\nvar (\n\tany = 1\n)\n"},
		"constant of an enum":   {sibling: "package p\n\nconst (\n\tnone = iota\n\tany\n\tall\n)\n"},
		"enum with CRLF":        {sibling: "package p\r\n\r\nconst (\r\n\tnone = iota\r\n\tany\r\n\tall\r\n)\r\n"},
		"only uses of the type": {sibling: "package p\n\nvar b any\n\nfunc anyOf(v any) {}\n", wantFix: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "sibling.go"), []byte(tt.sibling), 0o600); err != nil {
				t.Fatal(err)
			}

			failures := lintSource(t, filepath.Join(dir, "p.go"), src, &rule.UseAnyRule{}, lint.Go122)
			if len(failures) != 1 {
				t.Fatalf("got %d failures, want 1", len(failures))
			}
			if got := failures[0].Fix != nil; got != tt.wantFix {
				t.Errorf("got a fix: %t, want %t", got, tt.wantFix)
			}
		})
	}
}
