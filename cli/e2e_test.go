// Package cli_test runs revive as a separate process and checks its exit code and output.
package cli_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mgechev/revive/cli"
)

func TestMain(m *testing.M) {
	if os.Getenv("REVIVE_E2E_RUN_REVIVE") == "1" {
		cli.RunRevive()
		return
	}

	m.Run()
}

type reviveResult struct {
	exitCode int
	stdout   string
	stderr   string
}

func runRevive(t *testing.T, homeConfig, xdgConfig string, args ...string) reviveResult {
	t.Helper()

	return runCmd(t, reviveCmd(t, homeConfig, xdgConfig, args...))
}

// reviveCmd returns the command that runs revive in testdata.
func reviveCmd(t *testing.T, homeConfig, xdgConfig string, args ...string) *exec.Cmd {
	t.Helper()

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("getting executable: %v", err)
	}

	cmd := exec.CommandContext(t.Context(), self, args...)
	cmd.Dir = "testdata"
	home, xdg := t.TempDir(), t.TempDir()
	writeConfig(t, home, homeConfig)
	writeConfig(t, xdg, xdgConfig)
	cmd.Env = []string{"REVIVE_E2E_RUN_REVIVE=1", "HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + xdg}
	return cmd
}

func runCmd(t *testing.T, cmd *exec.Cmd) reviveResult {
	t.Helper()

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err := cmd.Run()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return reviveResult{
			exitCode: exitErr.ExitCode(),
			stdout:   stdoutBuf.String(),
			stderr:   stderrBuf.String(),
		}
	}
	if err != nil {
		t.Fatalf("running revive: %v", err)
	}
	return reviveResult{
		stdout: stdoutBuf.String(),
		stderr: stderrBuf.String(),
	}
}

func writeConfig(t *testing.T, dir, content string) {
	t.Helper()

	if content == "" {
		return
	}
	writeFile(t, filepath.Join(dir, "revive.toml"), content)
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()

	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRevive(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		homeConfig   string // revive.toml in $HOME
		xdgConfig    string // revive.toml in $XDG_CONFIG_HOME
		wantExitCode int
		wantStdout   []string // substrings; no entry means stdout must be empty
		noStdout     []string // substrings stdout must not contain
		wantStderr   []string // substrings
	}{
		{
			name:       "version",
			args:       []string{"-version"},
			wantStdout: []string{"version"},
		},
		{
			name: "clean file",
			args: []string{"clean.go"},
		},
		{
			name: "clean file with exit status",
			args: []string{"-set_exit_status", "clean.go"},
		},
		{
			name:       "failures are reported but exit code is zero",
			args:       []string{"bad.go"},
			wantStdout: []string{"bad.go:1:1: should have a package comment", "bad.go:3:1: exported function Bad should have comment or be unexported"},
		},
		{
			name:         "failures with exit status",
			args:         []string{"-set_exit_status", "bad.go"},
			wantExitCode: 1,
			wantStdout:   []string{"bad.go:3:1: exported function Bad should have comment or be unexported"},
		},
		{
			name:       "config enables only one rule",
			args:       []string{"-config", "exported.toml", "bad.go"},
			wantStdout: []string{"exported function Bad should have comment or be unexported"},
		},
		{
			name: "config from $XDG_CONFIG_HOME",
			xdgConfig: `error-code = 5
		[rule.exported]
severity = "error"`,
			args:         []string{"bad.go"},
			wantExitCode: 5,
			wantStdout:   []string{"exported function Bad should have comment or be unexported"},
		},
		{
			name: "config from $HOME",
			homeConfig: `warning-code = 3
[rule.exported]`,
			args:         []string{"bad.go"},
			wantExitCode: 3,
			wantStdout:   []string{"exported function Bad should have comment or be unexported"},
		},
		{
			name: "config from $XDG_CONFIG_HOME wins over the one from $HOME",
			homeConfig: `warning-code = 3
[rule.exported]`,
			xdgConfig: `error-code = 5
		[rule.exported]
severity = "error"`,
			args:         []string{"bad.go"},
			wantExitCode: 5,
			wantStdout:   []string{"exported function Bad should have comment or be unexported"},
		},
		{
			name:       "no config file in $XDG_CONFIG_HOME or $HOME enables the default rules",
			args:       []string{"bad.go"},
			wantStdout: []string{"bad.go:1:1: should have a package comment"},
		},
		{
			name: "excluded file",
			args: []string{"-set_exit_status", "-exclude", "bad.go", "./..."},
		},
		{
			name:         "warning-code",
			args:         []string{"-config", "warning_code.toml", "bad.go"},
			wantExitCode: 3,
			wantStdout:   []string{"exported function Bad should have comment or be unexported"},
		},
		{
			name:         "error-code",
			args:         []string{"-config", "error_code.toml", "bad.go"},
			wantExitCode: 5,
			wantStdout:   []string{"exported function Bad should have comment or be unexported"},
		},
		{
			name:         "error-code wins over warning-code",
			args:         []string{"-config", "both_codes.toml", "bad.go"},
			wantExitCode: 5,
			wantStdout:   []string{"should have a package comment", "exported function Bad should have comment or be unexported"},
		},
		{
			name: "no failures ignore error-code and warning-code",
			args: []string{"-config", "both_codes.toml", "clean.go"},
		},
		{
			name:         "set_exit_status overrides error-code and warning-code",
			args:         []string{"-set_exit_status", "-config", "both_codes.toml", "bad.go"},
			wantExitCode: 1,
			wantStdout:   []string{"exported function Bad should have comment or be unexported"},
		},
		{
			name: "multiple excludes",
			args: []string{"-set_exit_status", "-exclude", "bad.go", "-exclude", "clean.go", "./..."},
		},
		{
			name:       "paths file lints the listed files that exist",
			args:       []string{"-paths-file", "paths.bin"},
			wantStdout: []string{"bad.go:3:1: exported function Bad should have comment or be unexported"},
			// Linted together, bad.go and clean.go have a package comment; ../testdata/bad.go is outside, so not linted.
			noStdout: []string{"should have a package comment", filepath.FromSlash("../testdata/bad.go")},
		},
		{
			name:         "empty paths file name",
			args:         []string{"-paths-file", ""},
			wantExitCode: 1,
			wantStderr:   []string{"reading the paths file"},
		},
		{
			name: "paths file without Go files lints nothing",
			args: []string{"-set_exit_status", "-paths-file", "no-go-paths.bin"},
		},
		{
			name:       "paths file of one path ending in a line break",
			args:       []string{"-paths-file", "line-path.bin"},
			wantStdout: []string{"bad.go:3:1: exported function Bad should have comment or be unexported"},
		},
		{
			name:         "paths file split by line breaks",
			args:         []string{"-paths-file", "lines-paths.bin"},
			wantExitCode: 1,
			wantStderr:   []string{"paths file lines-paths.bin has line breaks but no NUL separators"},
		},
		{
			name:         "paths file with files to lint",
			args:         []string{"-paths-file", "paths.bin", "bad.go"},
			wantExitCode: 1,
			wantStderr:   []string{"-paths-file cannot be combined with files or packages to lint"},
		},
		{
			name:         "missing paths file",
			args:         []string{"-paths-file", "missing.bin"},
			wantExitCode: 1,
			wantStderr:   []string{"reading the paths file"},
		},
		{
			name:       "max open files",
			args:       []string{"-max_open_files", "1", "bad.go"},
			wantStdout: []string{"bad.go:3:1: exported function Bad should have comment or be unexported"},
		},
		{
			name:         "invalid max open files",
			args:         []string{"-max_open_files", "many", "bad.go"},
			wantExitCode: 2,
			wantStdout:   []string{"Example:"}, // a flag error prints the banner on stdout and the usage on stderr
			wantStderr:   []string{`invalid value "many" for flag -max_open_files`},
		},
		{
			name:       "help",
			args:       []string{"-help"},
			wantStdout: []string{"Example:"},
			wantStderr: []string{"-config", "-exclude", "-fix", "-fix-rules", "-formatter", "-max_open_files", "-paths-file", "-set_exit_status", "-version"},
		},
		{
			name:       "json formatter",
			args:       []string{"-formatter", "json", "bad.go"},
			wantStdout: []string{`"RuleName":"exported","Category":"comments"`},
		},
		{
			name:         "missing config file",
			args:         []string{"-config", "missing.toml", "clean.go"},
			wantExitCode: 1,
			wantStderr:   []string{"cannot read the config file"},
		},
		{
			name:         "invalid config file",
			args:         []string{"-config", "invalid.toml", "clean.go"},
			wantExitCode: 1,
		},
		{
			name:         "unknown formatter",
			args:         []string{"-formatter", "unknown", "bad.go"},
			wantExitCode: 1,
			wantStderr:   []string{"unknown formatter unknown"},
		},
		{
			name:         "unknown rule to fix",
			args:         []string{"-fix-rules", "exported,unknown", "bad.go"},
			wantExitCode: 1,
			wantStderr:   []string{`cannot find rule to fix: "unknown"`},
		},
		{
			name:         "unknown flag",
			args:         []string{"-unknown"},
			wantExitCode: 2,
			wantStdout:   []string{"Example:"},
			wantStderr:   []string{"flag provided but not defined: -unknown"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runRevive(t, tt.homeConfig, tt.xdgConfig, tt.args...)

			if got.exitCode != tt.wantExitCode {
				t.Errorf("exit code = %d, want %d\nstdout: %s\nstderr: %s", got.exitCode, tt.wantExitCode, got.stdout, got.stderr)
			}
			if len(tt.wantStdout) == 0 && got.stdout != "" {
				t.Errorf("stdout = %q, want empty", got.stdout)
			}
			for _, w := range tt.wantStdout {
				if !strings.Contains(got.stdout, w) {
					t.Errorf("stdout = %q, want it to contain %q", got.stdout, w)
				}
			}
			for _, w := range tt.noStdout {
				if strings.Contains(got.stdout, w) {
					t.Errorf("stdout = %q, want it not to contain %q", got.stdout, w)
				}
			}
			for _, w := range tt.wantStderr {
				if !strings.Contains(got.stderr, w) {
					t.Errorf("stderr = %q, want it to contain %q", got.stderr, w)
				}
			}
		})
	}
}

func TestReviveFix(t *testing.T) {
	const src = `package p

func f(s []int) {
	n := 0
	for i, _ := range s {
		n += 1
	}
	var m interface{} = nil
	return
}
`
	const allFixed = `package p

func f(s []int) {
	n := 0
	for i := range s {
		n++
	}
	var m any
}
`
	const config = `
[rule.increment-decrement]
[rule.package-comments]
[rule.range]
[rule.unnecessary-stmt]
[rule.use-any]
[rule.var-declaration]
`
	const twoRulesFixed = `package p

func f(s []int) {
	n := 0
	for i := range s {
		n += 1
	}
	var m interface{} = nil
}
`
	for name, tt := range map[string]struct {
		args         []string
		wantExitCode int
		wantFailures int
		wantStdout   string // substring
		wantFile     string
	}{
		"not set": {wantFailures: 6, wantStdout: "should replace n += 1 with n++", wantFile: src},
		"all rules": {
			args:         []string{"-fix", "-set_exit_status"},
			wantExitCode: 1, // for the failure that remains
			wantFailures: 1,
			wantStdout:   "should have a package comment",
			wantFile:     allFixed,
		},
		"some rules, one not enabled": {
			args:         []string{"-fix-rules", "range, unnecessary-stmt,atomic"},
			wantFailures: 4,
			wantStdout:   "should replace n += 1 with n++",
			wantFile:     twoRulesFixed,
		},
		"some rules, flag repeated": {
			args:         []string{"-fix-rules", "range", "-fix-rules", "unnecessary-stmt"},
			wantFailures: 4,
			wantStdout:   "should replace n += 1 with n++",
			wantFile:     twoRulesFixed,
		},
		"unknown formatter": {
			args:         []string{"-fix", "-formatter", "unknown"},
			wantExitCode: 1,
			wantFile:     src,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "p.go")
			writeFile(t, file, src)
			writeFile(t, filepath.Join(dir, "go.mod"), "module p\n\ngo 1.22\n")

			got := runRevive(t, config, "", append(tt.args, file)...)
			if strings.Count(got.stdout, "\n") != tt.wantFailures || !strings.Contains(got.stdout, tt.wantStdout) {
				t.Errorf("stdout = %q, want %d failures with %q\nstderr: %s", got.stdout, tt.wantFailures, tt.wantStdout, got.stderr)
			}
			if got.exitCode != tt.wantExitCode {
				t.Errorf("exit code = %d, want %d", got.exitCode, tt.wantExitCode)
			}

			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if string(content) != tt.wantFile {
				t.Errorf("got:\n%s\nwant:\n%s", content, tt.wantFile)
			}
		})
	}
}

// The failures that remain are those of the last round, in which the files are linted again.
func TestReviveFixReportsRemaining(t *testing.T) {
	const config = "[rule.increment-decrement]\n[rule.package-naming]\n"
	for name, tt := range map[string]struct {
		args  []string
		stdin string
	}{
		"file argument":             {args: []string{"p.go"}},
		"paths file read only once": {args: []string{"-paths-file", "/dev/stdin"}, stdin: "p.go\x00"},
	} {
		t.Run(name, func(t *testing.T) {
			if tt.stdin != "" && runtime.GOOS == "windows" {
				t.Skip("Windows has no /dev/stdin")
			}
			cmd := reviveCmd(t, config, "", append([]string{"-fix", "-set_exit_status"}, tt.args...)...)
			cmd.Dir = t.TempDir()
			cmd.Stdin = strings.NewReader(tt.stdin)
			writeFile(t, filepath.Join(cmd.Dir, "p.go"), "package util\n\nfunc f(i int) {\n\ti += 1\n}\n")

			got := runCmd(t, cmd)
			if strings.Count(got.stdout, "\n") != 1 || !strings.Contains(got.stdout, "bad package name") {
				t.Errorf("stdout = %q, want only the failure without a fix\nstderr: %s", got.stdout, got.stderr)
			}
			if got.exitCode != 1 {
				t.Errorf("exit code = %d, want 1 for the failure that remains", got.exitCode)
			}
		})
	}
}

func TestReviveFixReportsDespiteError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write to a read-only file")
	}
	dir := t.TempDir()
	name := filepath.Join(dir, "p.go")
	if err := os.WriteFile(name, []byte("package p\n\nfunc f(i int) {\n\ti += 1\n}\n"), 0o400); err != nil {
		t.Fatal(err)
	}

	got := runRevive(t, "[rule.increment-decrement]\n", "", "-fix", name)
	if !strings.Contains(got.stdout, "should replace i += 1 with i++") {
		t.Errorf("stdout = %q, want the failure that could not be fixed", got.stdout)
	}
	if !strings.Contains(got.stderr, "fixing "+name) {
		t.Errorf("stderr = %q, want the error of the file", got.stderr)
	}
	if got.exitCode != 1 {
		t.Errorf("exit code = %d, want 1", got.exitCode)
	}
}
