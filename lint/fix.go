package lint

import "go/token"

// Fix is an edit of a source file that resolves a [Failure].
//
// A rule sets one only if the edit is safe: the code still compiles, does the same, and loses no comment.
type Fix struct {
	// Filename is the file to edit; the linter sets it. Unlike [FailurePosition], it ignores //line directives.
	Filename string
	// Source is the content of the file that Start and End refer to; the linter sets it.
	Source []byte
	// Start and End are the byte offsets of the replaced text, End excluded. If they are equal, NewText is inserted.
	Start, End int
	// NewText replaces the text from Start to End.
	NewText string
}

// NewFix returns the fix that replaces the code from pos to end with newText,
// or nil if that would delete a comment.
func (f *File) NewFix(pos, end token.Pos, newText string) *Fix {
	for _, comment := range f.AST.Comments {
		if comment.Pos() < end && pos < comment.End() {
			return nil
		}
	}
	return &Fix{
		Start:   f.ToPosition(pos).Offset,
		End:     f.ToPosition(end).Offset,
		NewText: newText,
	}
}
