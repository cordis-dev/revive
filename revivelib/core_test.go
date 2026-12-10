package revivelib_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mgechev/revive/config"
	"github.com/mgechev/revive/lint"
	"github.com/mgechev/revive/revivelib"
	"github.com/mgechev/revive/rule"
)

func TestReviveLint(t *testing.T) {
	// ARRANGE
	revive := getMockRevive(t)

	// ACT
	failures, err := revive.Lint(revivelib.Include("../testdata/if_return.go"))
	if err != nil {
		t.Fatal(err)
	}

	// ASSERT
	failureList := []lint.Failure{}

	for failure := range failures {
		failureList = append(failureList, failure)
	}

	const expected = 5

	got := len(failureList)
	if got != expected {
		t.Fatalf("Expected failures to have %d failures, but it has %d.", expected, got)
	}
}

func TestReviveLintFiles(t *testing.T) {
	tests := []struct {
		name     string
		files    []string
		excludes []string
		want     []string
	}{
		{
			name: "no files",
		},
		{
			// clean.go has the package comment bad.go lacks, so only linted together does the package have one.
			name:  "files of one directory are one package",
			files: []string{"../cli/testdata/bad.go", "../cli/testdata/clean.go"},
			want:  []string{"exported function Bad should have comment or be unexported"},
		},
		{
			name:  "a file listed twice, spelled two ways, is linted once",
			files: []string{"../cli/testdata/bad.go", "../cli/testdata/./bad.go", "../cli/testdata/clean.go"},
			want:  []string{"exported function Bad should have comment or be unexported"},
		},
		{
			name:     "an exclude pattern matches a file spelled another way",
			files:    []string{"../cli/testdata/bad.go", "../cli/testdata/clean.go"},
			excludes: []string{"./../cli/testdata/bad.go"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := lintFilesMessages(t, tt.files, tt.excludes)
			if !slices.Equal(got, tt.want) {
				t.Errorf("failures = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReviveLintFilesSkipsBuildIgnoredFiles(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "p.go")
	gen := filepath.Join(dir, "gen.go")
	writeFile(t, lib, "// Package p is a library.\npackage p\n\nfunc G() {}\n")
	// Linted with p.go, this generator would make p a main package, whose exported functions need no comment.
	writeFile(t, gen, "//go:build ignore\n\npackage main\n\nfunc main() {}\n")

	got := lintFilesMessages(t, []string{lib, gen}, nil)
	want := []string{"exported function G should have comment or be unexported"}
	if !slices.Equal(got, want) {
		t.Errorf("failures = %q, want %q", got, want)
	}
}

// lintFilesMessages returns the messages of the failures LintFiles finds in files.
func lintFilesMessages(t *testing.T, files, excludes []string) []string {
	t.Helper()
	failures, err := getMockRevive(t).LintFiles(files, excludes)
	if err != nil {
		t.Fatal(err)
	}
	var messages []string
	for failure := range failures {
		messages = append(messages, failure.Failure)
	}
	return messages
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReviveFormat(t *testing.T) {
	t.Setenv("NO_COLOR", "true")
	// ARRANGE
	revive := getMockRevive(t)

	failuresChan, err := revive.Lint(revivelib.Include("../testdata/if_return.go"))
	if err != nil {
		t.Fatal(err)
	}

	// ACT
	failures, exitCode, err := revive.Format("stylish", failuresChan)
	// ASSERT
	if err != nil {
		t.Fatal(err)
	}

	errorMsgs := []string{
		"(91, 3)  https://revive.run/r#unreachable-code  unreachable code after this statement",
		"(98, 3)  https://revive.run/r#unreachable-code  unreachable code after this statement",
		"(15, 2)  https://revive.run/r#if-return         redundant if ...; err != nil check, just return error instead.",
		"(88, 3)  https://revive.run/r#if-return         redundant if ...; err != nil check, just return error instead.",
		"(95, 3)  https://revive.run/r#if-return         redundant if ...; err != nil check, just return error instead.",
	}
	for _, errorMsg := range errorMsgs {
		if !strings.Contains(failures, errorMsg) {
			t.Fatalf("Expected formatted failures\n'%s'\nto contain\n'%s', but it didn't.", failures, errorMsg)
		}
	}

	const expected = 1
	if exitCode != expected {
		t.Fatalf("Expected exit code to be %d, but it was %d.", expected, exitCode)
	}
}

type mockRule struct{}

func (*mockRule) Name() string {
	return "mock-rule"
}

func (*mockRule) Apply(_ *lint.File, _ lint.Arguments) []lint.Failure {
	return nil
}

func getMockRevive(t *testing.T) *revivelib.Revive {
	t.Helper()

	conf, err := config.GetConfig("../defaults.toml")
	if err != nil {
		t.Fatal(err)
	}

	revive, err := revivelib.New(
		conf,
		true,
		2048,
		revivelib.NewExtraRule(&rule.IfReturnRule{}, lint.RuleConfig{}),
		revivelib.NewExtraRule(&mockRule{}, lint.RuleConfig{}),
	)
	if err != nil {
		t.Fatal(err)
	}

	return revive
}
