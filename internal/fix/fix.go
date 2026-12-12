// Package fix applies the fixes of failures to the source files.
package fix

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/mgechev/revive/lint"
)

var (
	lf   = []byte("\n")
	crlf = []byte("\r\n")
)

// Apply writes the fixes of the failures to the files they belong to and returns how many it applied.
// It leaves out a fix that overlaps another one, or whose file changed since it was linted: linting the files again
// finds it, if it still holds. A file that cannot be fixed stays as it is, and the error tells why; the others are fixed.
func Apply(failures []lint.Failure) (int, error) {
	fixes := map[string][]lint.Fix{}
	for _, failure := range failures {
		if failure.Fix == nil {
			continue
		}
		// The same file may be linted under two names, such as a.go and ./a.go.
		name, err := filepath.Abs(failure.Fix.Filename)
		if err != nil {
			return 0, fmt.Errorf("fixing %s: %w", failure.Fix.Filename, err)
		}
		fixes[name] = append(fixes[name], *failure.Fix)
	}

	total := 0
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(fixes)) {
		applied, err := applyToFile(name, fixes[name])
		if err != nil {
			errs = append(errs, fmt.Errorf("fixing %s: %w", name, err))
		}
		total += applied
	}
	return total, errors.Join(errs...)
}

func applyToFile(name string, fixes []lint.Fix) (int, error) {
	src, err := os.ReadFile(name) //nolint:gosec // G304: the file was just linted
	if err != nil {
		return 0, err
	}
	fixes = slices.DeleteFunc(fixes, func(f lint.Fix) bool { return !bytes.Equal(f.Source, src) })
	if len(fixes) == 0 {
		return 0, nil
	}
	fixes = withoutOverlaps(fixes)
	fixed, err := Source(src, fixes)
	if err != nil {
		return 0, err
	}
	if err := overwrite(name, src, fixed); err != nil {
		return 0, err
	}
	return len(fixes), nil
}

// overwrite replaces the content of the file, or puts the old content back if that fails, as it does on a full disk.
// Unlike [os.WriteFile], it does not empty the file first. The file keeps its permissions and links.
func overwrite(name string, old, content []byte) error {
	file, err := os.OpenFile(name, os.O_WRONLY, 0) //nolint:gosec // G304: the file was just linted
	if err != nil {
		return err
	}
	err = writeAll(file, content)
	if err != nil {
		err = errors.Join(err, writeAll(file, old))
	}
	return errors.Join(err, file.Close())
}

// writeAll makes content the whole content of the file.
func writeAll(file *os.File, content []byte) error {
	if _, err := file.WriteAt(content, 0); err != nil {
		return err
	}
	return file.Truncate(int64(len(content)))
}

// Source returns src with the fixes applied, except those that overlap another one. The result is formatted
// if src was, and has the line endings of src. It returns an error if the result is not valid Go code.
func Source(src []byte, fixes []lint.Fix) ([]byte, error) {
	var fixed []byte
	end := 0
	for _, f := range withoutOverlaps(fixes) {
		if f.End < f.Start || f.End > len(src) {
			return nil, fmt.Errorf("fix of bytes %d to %d is outside of the file", f.Start, f.End)
		}
		fixed = append(fixed, src[end:f.Start]...)
		fixed = append(fixed, f.NewText...)
		end = f.End
	}
	fixed = append(fixed, src[end:]...)

	// format.Source would not do: it accepts fragments of a file too.
	if _, err := parser.ParseFile(token.NewFileSet(), "", fixed, parser.SkipObjectResolution); err != nil {
		return nil, fmt.Errorf("the fixed code is invalid: %w", err)
	}

	// gofmt ends lines with \n, so a file with \r\n is formatted without them.
	hasCRLF := bytes.Contains(src, crlf) && bytes.Count(src, crlf) == bytes.Count(src, lf)
	if hasCRLF {
		src = bytes.ReplaceAll(src, crlf, lf)
		fixed = bytes.ReplaceAll(fixed, crlf, lf)
	}
	formatted, err := format.Source(src)
	if err != nil {
		return nil, fmt.Errorf("formatting the code: %w", err)
	}
	if bytes.Equal(formatted, src) {
		fixed, err = format.Source(fixed)
		if err != nil {
			return nil, fmt.Errorf("formatting the fixed code: %w", err)
		}
	}
	if hasCRLF {
		fixed = bytes.ReplaceAll(fixed, lf, crlf)
	}
	return fixed, nil
}

// withoutOverlaps returns the fixes in the order of their positions, without those that overlap an earlier one.
func withoutOverlaps(fixes []lint.Fix) []lint.Fix {
	sorted := slices.SortedStableFunc(slices.Values(fixes), func(a, b lint.Fix) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End))
	})
	var result []lint.Fix
	start, end := -1, 0
	for _, f := range sorted {
		// Two insertions at one place do not overlap, but come from one problem reported twice.
		if f.Start < end || f.Start == start {
			continue
		}
		start, end = f.Start, f.End
		result = append(result, f)
	}
	return result
}
