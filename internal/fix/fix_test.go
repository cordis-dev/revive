package fix_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgechev/revive/internal/fix"
	"github.com/mgechev/revive/lint"
)

func TestSource(t *testing.T) {
	const src = "package p\n\nvar a, b = 1, 2\n"
	tests := []struct {
		name  string
		src   string
		fixes []lint.Fix
		want  string
	}{
		{
			name:  "in any order",
			src:   src,
			fixes: []lint.Fix{{Start: 25, End: 26, NewText: "20"}, {Start: 22, End: 23, NewText: "10"}},
			want:  "package p\n\nvar a, b = 10, 20\n",
		},
		{
			name:  "overlapping fix is left out",
			src:   src,
			fixes: []lint.Fix{{Start: 22, End: 26, NewText: "3, 4"}, {Start: 25, End: 26, NewText: "5"}},
			want:  "package p\n\nvar a, b = 3, 4\n",
		},
		{
			name:  "repeated insertion is left out",
			src:   src,
			fixes: []lint.Fix{{Start: 23, End: 23, NewText: "0"}, {Start: 23, End: 23, NewText: "0"}},
			want:  "package p\n\nvar a, b = 10, 2\n",
		},
		{
			name:  "formatted source stays formatted",
			src:   "package p\n\nvar (\n\ta  = 1\n\tbc = 2\n)\n",
			fixes: []lint.Fix{{Start: 26, End: 28, NewText: "b"}},
			want:  "package p\n\nvar (\n\ta = 1\n\tb = 2\n)\n",
		},
		{
			name:  "formatted source with CRLF stays formatted",
			src:   "package p\r\n\r\nvar (\r\n\ta  = 1\r\n\tbc = 2\r\n)\r\n",
			fixes: []lint.Fix{{Start: 30, End: 32, NewText: "b"}},
			want:  "package p\r\n\r\nvar (\r\n\ta = 1\r\n\tb = 2\r\n)\r\n",
		},
		{
			name:  "unformatted source is not formatted",
			src:   "package p\r\n\r\nvar a   = 1\r\n",
			fixes: []lint.Fix{{Start: 23, End: 24, NewText: "2"}},
			want:  "package p\r\n\r\nvar a   = 2\r\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := fix.Source([]byte(tt.src), tt.fixes)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyKeepsFileIfFixIsInvalid(t *testing.T) {
	const src = "package p\n"
	for name, f := range map[string]lint.Fix{
		"invalid code":     {Start: 0, End: 7},
		"outside the file": {Start: 0, End: 100},
	} {
		t.Run(name, func(t *testing.T) {
			f.Filename = filepath.Join(t.TempDir(), "p.go")
			f.Source = []byte(src)
			if err := os.WriteFile(f.Filename, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}

			if _, err := fix.Apply([]lint.Failure{{Fix: &f}}); err == nil {
				t.Error("got no error")
			}

			got, err := os.ReadFile(f.Filename)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != src {
				t.Errorf("file changed to %q", got)
			}
		})
	}
}

func TestApplyFixesOtherFiles(t *testing.T) {
	const src = "package p\n"
	dir := t.TempDir()
	fixes := []lint.Fix{
		{Filename: "a.go", Source: []byte(src), Start: 0, End: 7},                              // invalid code
		{Filename: "b.go", Source: []byte("package old\n"), Start: 8, End: 11, NewText: "new"}, // the file has changed since
		{Filename: "c.go", Source: []byte(src), Start: 8, End: 9, NewText: "q"},
	}
	failures := make([]lint.Failure, 0, len(fixes))
	for _, f := range fixes {
		f.Filename = filepath.Join(dir, f.Filename)
		if err := os.WriteFile(f.Filename, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		failures = append(failures, lint.Failure{Fix: &f})
	}

	applied, err := fix.Apply(failures)
	if applied != 1 {
		t.Errorf("applied %d fixes, want 1", applied)
	}
	if err == nil || !strings.Contains(err.Error(), "a.go") || strings.Contains(err.Error(), "b.go") {
		t.Errorf("got error %v, want one only for a.go", err)
	}

	for name, want := range map[string]string{"a.go": src, "b.go": src, "c.go": "package q\n"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}
