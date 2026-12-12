package rule

import (
	"bytes"
	"go/ast"
	"go/token"

	"github.com/mgechev/revive/lint"
)

// EmptyLinesRule lints empty lines in blocks.
type EmptyLinesRule struct{}

// Apply applies the rule to given file.
func (r *EmptyLinesRule) Apply(file *lint.File, _ lint.Arguments) []lint.Failure {
	var failures []lint.Failure

	onFailure := func(failure lint.Failure) {
		failures = append(failures, failure)
	}

	w := lintEmptyLines{file, r.commentLines(file.CommentMap(), file), onFailure}
	ast.Walk(w, file.AST)
	return failures
}

// Name returns the rule name.
func (*EmptyLinesRule) Name() string {
	return "empty-lines"
}

type lintEmptyLines struct {
	file      *lint.File
	cmap      map[int]struct{}
	onFailure func(lint.Failure)
}

func (w lintEmptyLines) Visit(node ast.Node) ast.Visitor {
	block, ok := node.(*ast.BlockStmt)
	if !ok || len(block.List) == 0 {
		return w
	}

	w.checkStart(block)
	w.checkEnd(block)

	return w
}

func (w lintEmptyLines) checkStart(block *ast.BlockStmt) {
	blockStart := w.position(block.Lbrace)
	firstNode := block.List[0]
	firstStmt := w.position(firstNode.Pos())

	firstBlockLineIsStmt := firstStmt.Line-(blockStart.Line+1) <= 0
	_, firstBlockLineIsComment := w.cmap[blockStart.Line+1]
	if firstBlockLineIsStmt || firstBlockLineIsComment {
		return
	}

	w.onFailure(lint.Failure{
		Confidence: 1,
		Node:       block,
		Category:   lint.FailureCategoryStyle,
		Failure:    "extra empty line at the start of a block",
		Fix:        w.startFix(block),
	})
}

func (w lintEmptyLines) checkEnd(block *ast.BlockStmt) {
	blockEnd := w.position(block.Rbrace)
	lastNode := block.List[len(block.List)-1]
	lastStmt := w.position(lastNode.End())

	lastBlockLineIsStmt := (blockEnd.Line-1)-lastStmt.Line <= 0
	_, lastBlockLineIsComment := w.cmap[blockEnd.Line-1]
	if lastBlockLineIsStmt || lastBlockLineIsComment {
		return
	}

	w.onFailure(lint.Failure{
		Confidence: 1,
		Node:       block,
		Category:   lint.FailureCategoryStyle,
		Failure:    "extra empty line at the end of a block",
		Fix:        w.endFix(block),
	})
}

// startFix returns the fix that deletes the empty lines after the opening brace of the block.
func (w lintEmptyLines) startFix(block *ast.BlockStmt) *lint.Fix {
	content := w.file.Content()
	start := w.position(block.Lbrace).Offset
	start += bytes.IndexByte(content[start:], '\n') + 1
	text := bytes.TrimLeft(content[start:], " \t\r\n")
	end := len(content) - len(text)
	return w.deleteLines(start, bytes.LastIndexByte(content[:end], '\n')+1)
}

// endFix returns the fix that deletes the empty lines before the closing brace of the block.
func (w lintEmptyLines) endFix(block *ast.BlockStmt) *lint.Fix {
	content := w.file.Content()
	end := bytes.LastIndexByte(content[:w.position(block.Rbrace).Offset], '\n') + 1
	text := bytes.TrimRight(content[:end], " \t\r\n")
	return w.deleteLines(len(text)+bytes.IndexByte(content[len(text):], '\n')+1, end)
}

func (lintEmptyLines) deleteLines(start, end int) *lint.Fix {
	if start >= end {
		return nil
	}
	return &lint.Fix{Start: start, End: end}
}

func (w lintEmptyLines) position(pos token.Pos) token.Position {
	return w.file.ToPosition(pos)
}

func (*EmptyLinesRule) commentLines(cmap ast.CommentMap, file *lint.File) map[int]struct{} {
	result := map[int]struct{}{}

	for _, comments := range cmap {
		for _, comment := range comments {
			start := file.ToPosition(comment.Pos())
			end := file.ToPosition(comment.End())
			for i := start.Line; i <= end.Line; i++ {
				result[i] = struct{}{}
			}
		}
	}

	return result
}
