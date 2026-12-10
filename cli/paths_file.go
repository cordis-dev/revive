package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// readPathsFile returns the Go files pathsFile lists as NUL-separated paths relative to the working directory,
// in the order listed. It skips paths outside the working directory and files that are missing or not regular files
// (a link to a regular file counts as one), so a list made before some of its files were removed still lints the rest.
// A listed file it cannot check, as when access is denied, is an error rather than skipped.
func readPathsFile(pathsFile string) ([]string, error) {
	data, err := os.ReadFile(pathsFile) //nolint:gosec // G304: the user names the file to read
	if err != nil {
		return nil, fmt.Errorf("reading the paths file: %w", err)
	}
	// A line break at the end, as echo adds, would make the last path end in it and be skipped.
	text := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	// A list split by line breaks would be read as one path, and lint nothing.
	if !strings.Contains(text, "\x00") && strings.ContainsAny(text, "\r\n") {
		return nil, fmt.Errorf("paths file %s has line breaks but no NUL separators", pathsFile)
	}

	var files []string
	for file := range strings.SplitSeq(text, "\x00") {
		if filepath.Ext(file) != ".go" || !filepath.IsLocal(file) {
			continue
		}
		info, err := os.Stat(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("checking a file the paths file lists: %w", err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		files = append(files, file)
	}
	return files, nil
}
