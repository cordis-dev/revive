package rule

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/mgechev/revive/internal/astutils"
	"github.com/mgechev/revive/lint"
)

// AtomicRule lints usages of the `sync/atomic` package.
type AtomicRule struct{}

// Apply applies the rule to given file.
func (*AtomicRule) Apply(file *lint.File, _ lint.Arguments) []lint.Failure {
	var failures []lint.Failure
	walker := atomic{
		file:         file,
		pkgTypesInfo: file.Pkg.TypesInfo(),
		onFailure: func(failure lint.Failure) {
			failures = append(failures, failure)
		},
	}

	ast.Walk(walker, file.AST)

	return failures
}

// Name returns the rule name.
func (*AtomicRule) Name() string {
	return "atomic"
}

type atomic struct {
	file         *lint.File
	pkgTypesInfo *types.Info
	onFailure    func(lint.Failure)
}

func (w atomic) Visit(node ast.Node) ast.Visitor {
	n, ok := node.(*ast.AssignStmt)
	if !ok {
		return w
	}

	if len(n.Lhs) != len(n.Rhs) {
		return nil // skip assignment sub-tree
	}
	if len(n.Lhs) == 1 && n.Tok == token.DEFINE {
		return nil // skip assignment sub-tree
	}

	for i, right := range n.Rhs {
		call, ok := right.(*ast.CallExpr)
		if !ok {
			continue
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		pkgIdent, _ := sel.X.(*ast.Ident)
		if w.pkgTypesInfo != nil {
			pkgName, ok := w.pkgTypesInfo.Uses[pkgIdent].(*types.PkgName)
			if !ok || pkgName.Imported().Path() != "sync/atomic" {
				continue
			}
		}

		switch sel.Sel.Name {
		case "AddInt32", "AddInt64", "AddUint32", "AddUint64", "AddUintptr":
			left := n.Lhs[i]
			if len(call.Args) != 2 {
				continue
			}
			arg := call.Args[0]
			broken := false

			if uarg, ok := arg.(*ast.UnaryExpr); ok && uarg.Op == token.AND {
				broken = astutils.GoFmt(left) == astutils.GoFmt(uarg.X)
			} else if star, ok := left.(*ast.StarExpr); ok {
				broken = astutils.GoFmt(star.X) == astutils.GoFmt(arg)
			}

			if broken {
				w.onFailure(lint.Failure{
					Category:   lint.FailureCategoryLogic,
					Confidence: 1,
					Failure:    "direct assignment to atomic value",
					Node:       n,
					Fix:        w.fix(n, call, sel),
				})
			}
		}
	}
	return w
}

// fix returns the fix that keeps only the call of the assignment: the call stores its result itself.
// It returns nil if the assignment does more, as x += atomic.AddInt32(&x, 1) does, or if the call is not from sync/atomic.
func (w atomic) fix(assign *ast.AssignStmt, call *ast.CallExpr, fun *ast.SelectorExpr) *lint.Fix {
	if assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || !astutils.IsImportedPkg(w.file.AST, fun.X, "sync/atomic") {
		return nil
	}
	return w.file.NewFix(assign.Pos(), call.Pos(), "")
}
