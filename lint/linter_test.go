package lint_test

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgechev/revive/lint"
)

// goVersionRule reports the Go version detected for the package of every linted file, with an empty fix.
type goVersionRule struct{}

func (*goVersionRule) Name() string { return "go-version" }

func (*goVersionRule) Apply(file *lint.File, _ lint.Arguments) []lint.Failure {
	return []lint.Failure{{Confidence: 1, Failure: file.Pkg.GoVersion().String(), Fix: &lint.Fix{}}}
}

func TestLint_goVersionFromModFile(t *testing.T) {
	goVersion := func(t *testing.T, filename string) string {
		t.Helper()

		got := lintFile(t, filename, "package foo\n", []lint.Rule{&goVersionRule{}}, lint.Config{}, nil)
		if len(got) != 1 {
			t.Fatalf("expected exactly 1 failure, got %d: %+v", len(got), got)
		}
		return got[0].Failure
	}

	t.Run("go.mod file exists in a parent directory", func(t *testing.T) {
		rootDir := t.TempDir()
		err := os.WriteFile(filepath.Join(rootDir, "go.mod"), []byte("module example.com/test\n\ngo 1.21\n"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
		nestedDir := filepath.Join(rootDir, "nested", "dir", "structure")
		if err := os.MkdirAll(nestedDir, 0o750); err != nil {
			t.Fatal(err)
		}

		if got, want := goVersion(t, filepath.Join(nestedDir, "foo.go")), "1.21.0"; got != want {
			t.Errorf("detected Go version %q, want %q", got, want)
		}
	})

	t.Run("go.mod file does not exist", func(t *testing.T) {
		if got, want := goVersion(t, filepath.Join(t.TempDir(), "foo.go")), "1.0.0"; got != want {
			t.Errorf("detected Go version %q, want %q", got, want)
		}
	})
}

// Each package has the Go version of its own module, whatever modules the packages before it belong to.
func TestLint_goVersionPerModule(t *testing.T) {
	root := t.TempDir()
	want := map[string]string{}
	pkgs := []struct{ dir, modVersion, want string }{
		{"", "1.22", "1.22.0"},
		{"nested", "1.16", "1.16.0"},
		{"nested/pkg", "", "1.16.0"},
		{"nested2", "", "1.22.0"},
	}
	packages := make([][]string, 0, len(pkgs))
	for _, pkg := range pkgs {
		dir := filepath.Join(root, pkg.dir)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if pkg.modVersion != "" {
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n\ngo "+pkg.modVersion+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		file := filepath.Join(dir, "p.go")
		packages = append(packages, []string{file})
		want[file] = pkg.want
	}

	linter := lint.New(func(string) ([]byte, error) { return []byte("package p\n"), nil }, 0)
	failures, err := linter.Lint(packages, []lint.Rule{&goVersionRule{}}, lint.Config{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for failure := range failures {
		got[failure.Fix.Filename] = failure.Failure
	}
	if !maps.Equal(got, want) {
		t.Errorf("detected Go versions %v, want %v", got, want)
	}
}

func TestLint_noFixForVendoredFiles(t *testing.T) {
	for filename, want := range map[string]bool{
		"p.go":                                 true,
		filepath.Join("vendor", "p.go"):        true, // a package named vendor
		filepath.Join("myvendor", "a", "p.go"): true,
		filepath.Join("vendor", "example.com", "a", "p.go"):        false,
		filepath.Join("sub", "vendor", "example.com", "a", "p.go"): false,
	} {
		got := lintFile(t, filename, "package p\n", []lint.Rule{&goVersionRule{}}, lint.Config{}, nil)
		if len(got) != 1 {
			t.Fatalf("%s: expected exactly 1 failure, got %d: %+v", filename, len(got), got)
		}
		if hasFix := got[0].Fix != nil; hasFix != want {
			t.Errorf("%s: has a fix = %v, want %v", filename, hasFix, want)
		}
	}
}

// Files are vendored relative to their module, whatever the working directory is.
func TestLint_noFixForVendoredFilesOfModule(t *testing.T) {
	module := filepath.Join(t.TempDir(), "vendor", "module")
	vendored := filepath.Join(module, "vendor", "example.com", "a")
	if err := os.MkdirAll(vendored, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "go.mod"), []byte("module m\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for dir, want := range map[string]bool{module: true, vendored: false} {
		t.Chdir(dir)
		got := lintFile(t, "p.go", "package p\n", []lint.Rule{&goVersionRule{}}, lint.Config{}, nil)
		if len(got) != 1 {
			t.Fatalf("%s: expected exactly 1 failure, got %d: %+v", dir, len(got), got)
		}
		if hasFix := got[0].Fix != nil; hasFix != want {
			t.Errorf("%s: has a fix = %v, want %v", dir, hasFix, want)
		}
	}
}

// For modules older than Go 1.17, go mod vendor copies the go.mod files of the vendored modules too.
func TestLint_noFixForVendoredFilesWithModFile(t *testing.T) {
	vendor := filepath.Join(t.TempDir(), "vendor")
	module := filepath.Join(vendor, "example.com", "a")
	pkg := filepath.Join(module, "pkg")
	if err := os.MkdirAll(pkg, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Join(vendor, "modules.txt"), filepath.Join(module, "go.mod")} {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, dir := range []string{module, pkg} {
		got := lintFile(t, filepath.Join(dir, "p.go"), "package p\n", []lint.Rule{&goVersionRule{}}, lint.Config{}, nil)
		if len(got) != 1 {
			t.Fatalf("%s: expected exactly 1 failure, got %d: %+v", dir, len(got), got)
		}
		if got[0].Fix != nil {
			t.Errorf("%s: has a fix, want none", dir)
		}
	}
}

func TestLint_skipsGeneratedFiles(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   bool
	}{
		{"header before package", "// Code generated by some tool. DO NOT EDIT.\npackage foo\n", true},
		{"capitalized Generated", "// Code Generated by some tool. DO NOT EDIT.\npackage foo\n", false},
		{"missing trailing dot", "// Code generated by some tool. DO NOT EDIT\npackage foo\n", false},
		{"empty generator", "// Code generated  DO NOT EDIT.\npackage foo\n", true},
		{"prefix and suffix overlap", "// Code generated DO NOT EDIT.\npackage foo\n", false},
		{"trailing space", "// Code generated by some tool. DO NOT EDIT. \npackage foo\n", false},
		{"indented header", "\t\t// Code generated by some tool. DO NOT EDIT.\npackage foo\n", false},
		{"header after other comments", "// Copyright 2026.\n\n// Code generated by some tool. DO NOT EDIT.\n\n// Package foo.\npackage foo\n", true},
		{"header after package", "package foo\n// Code generated by some tool. DO NOT EDIT.\ntype foo int\n", false},
		{"header in raw string", "package foo\nconst s = `\n// Code generated by some tool. DO NOT EDIT.\n`\n", false},
		{"header without package clause", "// Code generated by some tool. DO NOT EDIT.\n", true},
		{"header with invalid body", "// Code generated by some tool. DO NOT EDIT.\npackage foo\nfunc {\n", true},
		{"header with CR and without newline", "// Code generated by some tool. DO NOT EDIT.\r", true},
		{"CRLF line endings", "// Code generated by some tool. DO NOT EDIT.\r\npackage foo\r\n", true},
		{"header after line longer than 64 KiB", "// " + strings.Repeat("a", 64*1024) + "\n// Code generated by some tool. DO NOT EDIT.\npackage foo\n", true},
	}

	// A file that is not skipped always produces a failure:
	// either the fake rule reports one, or the file is not valid Go and revive reports it as invalid.
	rules := []lint.Rule{&fakeRule{name: "rule1", failures: []lint.Failure{{Confidence: 1, Failure: "failure"}}}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := lintFile(t, "test.go", tt.source, rules, lint.Config{}, nil)
			if skipped := len(got) == 0; skipped != tt.want {
				t.Errorf("file skipped = %v, want %v (failures: %+v)", skipped, tt.want, got)
			}
		})
	}

	t.Run("generated files are linted with IgnoreGeneratedHeader", func(t *testing.T) {
		got := lintFile(t, "test.go", "// Code generated by some tool. DO NOT EDIT.\npackage foo\n", rules, lint.Config{IgnoreGeneratedHeader: true}, nil)
		if len(got) != 1 {
			t.Errorf("expected exactly 1 failure, got %d: %+v", len(got), got)
		}
	})
}
