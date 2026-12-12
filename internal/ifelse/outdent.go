package ifelse

import (
	"bytes"
	"go/ast"
	"go/token"
	"slices"

	"github.com/mgechev/revive/internal/astutils"
	"github.com/mgechev/revive/lint"
)

// outdentElse returns the fix that drops the else of last, the last "if" of the chain that starts at first,
// and moves the statements of the else block after the chain. It returns nil if that is not safe.
func outdentElse(file *lint.File, first, last *ast.IfStmt) *lint.Fix {
	elseBlock, ok := last.Else.(*ast.BlockStmt)
	if !ok {
		return nil
	}

	var inits []ast.Stmt
	for ifStmt := first; ifStmt != nil; ifStmt, _ = ifStmt.Else.(*ast.IfStmt) {
		if !neverFallsThrough(file, ifStmt.Body) {
			return nil
		}
		inits = append(inits, ifStmt.Init)
	}
	if names := declaredNames(inits); len(names) > 0 && mentions(elseBlock, nil, names) {
		return nil // the variables of the chain do not exist after it
	}
	if names := declaredNames(elseBlock.List); len(names) > 0 && !canWidenScope(file, first, names) {
		return nil
	}

	return replaceElse(file, last.Body, elseBlock)
}

// neverFallsThrough reports whether the block, which deviates the control flow, surely does:
// a call such as [log.Fatal] may be one of a logger that returns.
func neverFallsThrough(file *lint.File, block *ast.BlockStmt) bool {
	pkg := BlockBranch(block).Pkg
	if pkg == "" {
		return true
	}
	stmt, ok := block.List[len(block.List)-1].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := stmt.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && astutils.IsImportedPkg(file.AST, sel.X, pkg)
}

// declaredNames returns the names the statements declare in their own block.
func declaredNames(stmts []ast.Stmt) []string {
	var names []string
	add := func(ident *ast.Ident) {
		if ident.Name != "_" {
			names = append(names, ident.Name)
		}
	}
	for _, stmt := range stmts {
		switch stmt := stmt.(type) {
		case *ast.AssignStmt:
			if stmt.Tok != token.DEFINE {
				continue
			}
			for _, lhs := range stmt.Lhs {
				if ident, ok := lhs.(*ast.Ident); ok {
					add(ident)
				}
			}
		case *ast.DeclStmt:
			decl, ok := stmt.Decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						add(name)
					}
				case *ast.TypeSpec:
					add(spec.Name)
				}
			}
		}
	}
	return names
}

// canWidenScope reports whether the names can be declared in the block of the chain instead of its else block.
// They can if the function has them only in the chain, and no goto that could jump over their declaration.
func canWidenScope(file *lint.File, chain *ast.IfStmt, names []string) bool {
	for _, decl := range file.AST.Decls {
		if decl.Pos() <= chain.Pos() && chain.End() <= decl.End() {
			return !mentions(decl, chain, names) && !hasGoto(decl)
		}
	}
	return false
}

// mentions reports whether the node has one of the names outside of the skipped node.
// The names of fields and methods in selectors do not count.
func mentions(node, skipped ast.Node, names []string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil || n == skipped || found {
			return false
		}
		switch n := n.(type) {
		case *ast.SelectorExpr:
			found = mentions(n.X, skipped, names)
			return false
		case *ast.Ident:
			found = slices.Contains(names, n.Name)
		}
		return !found
	})
	return found
}

func hasGoto(node ast.Node) bool {
	return astutils.SeekNode[*ast.BranchStmt](node, func(n ast.Node) bool {
		branch, ok := n.(*ast.BranchStmt)
		return ok && branch.Tok == token.GOTO
	}) != nil
}

// replaceElse returns the fix that replaces the else with the text in its block, or nil if that could misplace a comment.
func replaceElse(file *lint.File, ifBlock, elseBlock *ast.BlockStmt) *lint.Fix {
	if file.NewFix(ifBlock.End(), elseBlock.Lbrace, "") == nil {
		return nil // there is a comment next to the else keyword
	}

	content := file.Content()
	start := file.ToPosition(elseBlock.Lbrace).Offset + 1
	end := file.ToPosition(elseBlock.Rbrace).Offset
	rest, _, _ := bytes.Cut(content[end+1:], []byte("\n"))
	if len(bytes.TrimSpace(rest)) > 0 {
		return nil
	}

	const space = " \t\r\n"
	block := bytes.TrimRight(content[start:end], space)
	text := bytes.TrimLeft(block, space)
	newText := ""
	if len(text) > 0 {
		indent := block[:len(block)-len(text)]
		newText = "\n\n" + string(indent[bytes.LastIndexByte(indent, '\n')+1:]) + string(text)
	}
	return &lint.Fix{Start: file.ToPosition(ifBlock.End()).Offset, End: end + 1, NewText: newText}
}
