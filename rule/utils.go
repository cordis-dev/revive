package rule

import (
	"bytes"
	"go/ast"
	"go/token"
	"regexp"
	"strings"

	"github.com/mgechev/revive/internal/config"
	"github.com/mgechev/revive/lint"
)

func srcLine(src []byte, p token.Position) string {
	// Run to end of line in both directions if not at line start/end.
	lo, hi := p.Offset, p.Offset+1
	for lo > 0 && src[lo-1] != '\n' {
		lo--
	}
	for hi < len(src) && src[hi-1] != '\n' {
		hi++
	}
	return string(src[lo:hi])
}

// deleteStmtFix returns the fix that deletes a statement, the space before it and the semicolon after it,
// or nil if a comment follows the statement on its line, or if code follows it that would move up to the line before,
// which may end in a comment.
func deleteStmtFix(file *lint.File, stmt ast.Stmt) *lint.Fix {
	content := file.Content()
	stmtStart, end := file.ToPosition(stmt.Pos()).Offset, file.ToPosition(stmt.End()).Offset
	start := len(bytes.TrimRight(content[:stmtStart], " \t\r\n"))

	line, _, _ := bytes.Cut(content[end:], []byte("\n"))
	rest := bytes.TrimLeft(line, " \t\r;")
	startsLine := bytes.Contains(content[start:stmtStart], []byte("\n"))
	if bytes.HasPrefix(rest, []byte("/")) || startsLine && len(rest) > 0 {
		return nil
	}
	end += bytes.LastIndexByte(line[:len(line)-len(rest)], ';') + 1
	return &lint.Fix{Start: start, End: end}
}

// deleteBreakFix returns the fix that deletes a useless break at the end of a case, or nil if the case is in a loop:
// the break may be meant for the loop, and deleting it would hide that bug.
func deleteBreakFix(file *lint.File, stmt ast.Stmt, inLoop bool) *lint.Fix {
	if inLoop {
		return nil
	}
	return deleteStmtFix(file, stmt)
}

// isRuleOption returns true if arg and name are the same after normalization.
func isRuleOption(arg, name string) bool {
	return config.NormalizeOption(arg) == config.NormalizeOption(name)
}

var normalizePathReplacer = strings.NewReplacer("-", "", "_", "", ".", "")

// normalizePath removes hyphens, underscores, and dots from the name
//
// Example: normalizePath("foo.bar-_buz") -> "foobarbuz".
func normalizePath(name string) string {
	return normalizePathReplacer.Replace(name)
}

// isVersionPath checks if a directory name is a version directory (v1, V2, etc.)
func isVersionPath(name string) bool {
	if len(name) < 2 || (name[0] != 'v' && name[0] != 'V') {
		return false
	}

	for i := 1; i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}

	return true
}

var directiveCommentRE = regexp.MustCompile("^//(line |extern |export |[a-z0-9]+:[a-z0-9])") // see https://go-review.googlesource.com/c/website/+/442516/1..2/_content/doc/comment.md#494

func isDirectiveComment(line string) bool {
	return directiveCommentRE.MatchString(line)
}

// newInternalFailureError returns a slice of Failure with a single internal failure in it.
func newInternalFailureError(e error) []lint.Failure {
	return []lint.Failure{lint.NewInternalFailure(e.Error())}
}
