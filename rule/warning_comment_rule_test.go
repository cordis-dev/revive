package rule_test

import (
	"go/ast"
	"testing"

	"github.com/mgechev/revive/lint"
	"github.com/mgechev/revive/rule"
)

// TestWarningCommentRule tests the warning-comment rule.
func TestWarningCommentRule(t *testing.T) {
	r := &rule.WarningCommentRule{}

	if got, want := r.Name(), "warning-comment"; got != want {
		t.Errorf("r.Name() = %q, want %q", got, want)
	}

	testFile := &lint.File{
		Name: "test.go",
		AST: makeASTWithComments([]string{
			"// Regular comment",
			"//TODO: Fix this later",
			"// todo: Another thing to fix",
			"// FIXME: This is a bug",
			"/* TODO: Multiline\n\t\t\t   comment with a warning */",
			"/* Regular multiline\n\t\t\t   comment */",
			"//go:generate command",
			"// XXX: Deprecated code",
		}),
	}

	failures := r.Apply(testFile, nil)

	// We should have 5 failures (TODO, todo, FIXME, TODO in multiline, XXX)
	wantFailures := 5
	if got := len(failures); got != wantFailures {
		t.Errorf("Expected %d failures, got %d", wantFailures, got)
	}

	expectedMsg := "warning comment detected, consider resolving the issue"
	for i, failure := range failures {
		if failure.Failure != expectedMsg {
			t.Errorf("failure[%d].Failure = %q, want %q", i, failure.Failure, expectedMsg)
		}
	}
}

// makeASTWithComments returns a file holding one comment group per text.
func makeASTWithComments(commentTexts []string) *ast.File {
	file := &ast.File{}
	for _, text := range commentTexts {
		file.Comments = append(file.Comments, &ast.CommentGroup{List: []*ast.Comment{{Text: text}}})
	}
	return file
}
