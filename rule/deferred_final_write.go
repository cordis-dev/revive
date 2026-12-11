package rule

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/cfg"

	"github.com/mgechev/revive/internal/astutils"
	"github.com/mgechev/revive/lint"
)

// DeferredFinalWriteRule spots a deferred call that drops the error of the final write: Close on
// a [compress/gzip.Writer] or its drop-in replacement from github.com/klauspost/compress/gzip, an [archive/tar.Writer]
// or an [archive/zip.Writer], which writes the end of the archive, or Commit on a [database/sql.Tx]. If that write
// fails, the function still returns nil, and its caller reports success for a truncated archive or a transaction
// that was never stored.
//
// It asks type information which type a Close or Commit call belongs to. It type-checks a package only the first
// time a function returning an error defers such a call, and falls back to the syntax where the type information
// is missing.
type DeferredFinalWriteRule struct{}

// Apply applies the rule to given file.
func (*DeferredFinalWriteRule) Apply(file *lint.File, _ lint.Arguments) []lint.Failure {
	// Most files defer nothing the rule can report, as defer mu.Unlock(): skip the per-function walks for them.
	if astutils.SeekNode[*ast.DeferStmt](file.AST, isReportableDefer) == nil && !mayDeferFinalWriteLitVar(file.AST) {
		return nil
	}
	finder := &finalWriteFinder{file: file, imports: importPathsByName(file.AST)}
	ast.Inspect(file.AST, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncDecl:
			if n.Body != nil && returnsError(n.Type) {
				finder.checkBody(n.Type, n.Body)
			}
		case *ast.FuncLit:
			if returnsError(n.Type) {
				finder.checkBody(n.Type, n.Body)
			}
		}
		return true
	})
	return finder.failures
}

// Name returns the rule name.
func (*DeferredFinalWriteRule) Name() string {
	return "deferred-final-write"
}

// finalWrite is a method that does the final write of its receiver, so that its error must be checked.
type finalWrite struct {
	pkgPath, typeName, method string
	does                      string   // what the method does, for the failure message
	constructors              []string // the functions of pkgPath that return the receiver, for the syntax fallback
	// begins are the methods, of any type, that return the receiver, and whether they also return an error, for the
	// syntax fallback.
	begins map[string]bool
}

const gzipCloseDoes = "writes the last compressed block and the gzip trailer"

var finalWrites = []finalWrite{
	{"compress/gzip", "Writer", "Close", gzipCloseDoes, []string{"NewWriter", "NewWriterLevel"}, nil},
	{"github.com/klauspost/compress/gzip", "Writer", "Close", gzipCloseDoes, []string{"NewWriter", "NewWriterLevel"}, nil},
	{"archive/tar", "Writer", "Close", "writes the tar footer", []string{"NewWriter"}, nil},
	{"archive/zip", "Writer", "Close", "writes the zip central directory", []string{"NewWriter"}, nil},
	// The methods that begin a transaction are those of [database/sql.DB] and of github.com/jmoiron/sqlx. A Begin
	// method returning a single value, as that of gorm, returns another type.
	{"database/sql", "Tx", "Commit", "commits the transaction", nil, map[string]bool{
		"Begin": true, "BeginTx": true, "Beginx": true, "BeginTxx": true, "MustBegin": false, "MustBeginTx": false,
	}},
}

type finalWriteFinder struct {
	file     *lint.File
	info     *types.Info       // the package's type information once typesInfo has loaded it
	imports  map[string]string // import paths by the name the file uses for them
	failures []lint.Failure
}

// checkBody reports the final writes whose error the function of type fn with body drops in a deferred call.
func (f *finalWriteFinder) checkBody(fn *ast.FuncType, body *ast.BlockStmt) {
	result := errorResult(fn)
	var dropped []*ast.CallExpr
	args := map[*ast.Ident][]ast.Expr{}   // the arguments of called function literals by their parameters
	lits := map[*ast.Ident]*ast.FuncLit{} // the function literals assigned to variables, by the variables
	ast.Inspect(body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false // Apply checks its body on its own, if it returns an error.
		case *ast.AssignStmt:
			addLits(lits, n.Lhs, n.Rhs)
		case *ast.ValueSpec:
			addLits(lits, identExprs(n.Names), n.Values)
		case *ast.CallExpr:
			if lit := calledLit(lits, n.Fun); lit != nil {
				addLitArgs(args, lit, n.Args)
			}
		case *ast.DeferStmt:
			if lit := calledLit(lits, n.Call.Fun); lit != nil {
				dropped = append(dropped, droppedInLit(lit, result)...)
			} else if finalWriteMethod(n.Call) != nil {
				dropped = append(dropped, n.Call)
			}
		}
		return true
	})
	type droppedWrite struct {
		call  *ast.CallExpr
		sel   *ast.SelectorExpr
		write finalWrite
	}
	// Most deferred Close calls are on other types, as defer f.Close(): skip the walk for checked calls for them.
	var writes []droppedWrite
	for _, call := range dropped {
		sel := finalWriteMethod(call)
		for _, value := range argsOf(args, sel.X) {
			if write, ok := f.finalWriteOf(sel, value); ok {
				writes = append(writes, droppedWrite{call, sel, write})
				break
			}
		}
	}
	if len(writes) == 0 {
		return
	}
	type methodCall struct {
		method string
		recv   recvPath
	}
	var checked []methodCall
	for _, sel := range checkedFinalWrites(body) {
		for _, recv := range f.methodRecvPaths(sel, args) {
			checked = append(checked, methodCall{sel.Sel.Name, recv})
		}
	}
	for _, w := range writes {
		// A deferred call next to a checked one only cleans up on the paths that skip the checked one.
		if !slices.ContainsFunc(f.methodRecvPaths(w.sel, args), func(recv recvPath) bool {
			return !slices.ContainsFunc(checked, func(other methodCall) bool {
				return other.method == w.sel.Sel.Name && other.recv.equal(recv)
			})
		}) {
			continue
		}
		f.failures = append(f.failures, lint.Failure{
			Confidence: 0.8,
			Node:       w.call,
			Category:   lint.FailureCategoryErrors,
			Failure:    fmt.Sprintf("deferred %s drops its error, though it %s; check its error on the success path", astutils.GoFmt(w.sel), w.write.does),
		})
	}
}

// droppedInLit returns the calls that could be final writes made as statements of the deferred function literal
// lit, so that their results are dropped. It skips the calls made only when result, the named error result of the
// enclosing function, is not nil, as in if err != nil { tw.Close() } or after if err == nil { return }: the function
// then returns an error anyway. The control flow graph of lit tells which calls those are.
func droppedInLit(lit *ast.FuncLit, result *ast.Ident) []*ast.CallExpr {
	if !hasFinalWriteCall(lit.Body) {
		return nil // as defer func() { mu.Unlock() }(): skip building its control flow graph
	}
	var dropped []*ast.CallExpr
	blocks := cfg.New(lit.Body, func(call *ast.CallExpr) bool { return !isBuiltin(call.Fun, "panic") }).Blocks
	seen := make([]bool, len(blocks))
	queue := []*cfg.Block{blocks[0]}
	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		if seen[block.Index] {
			continue
		}
		seen[block.Index] = true
		for _, node := range block.Nodes {
			if stmt, ok := node.(*ast.ExprStmt); ok {
				if call, ok := ast.Unparen(stmt.X).(*ast.CallExpr); ok && finalWriteMethod(call) != nil {
					dropped = append(dropped, call)
				}
			}
		}
		// An if or for block ends with its condition: skip the successor reached only while err is not nil.
		// Range, select and type-switch blocks also have two successors but may have no nodes.
		succs := block.Succs
		if result != nil && len(succs) == 2 && len(block.Nodes) > 0 {
			cond, _ := block.Nodes[len(block.Nodes)-1].(ast.Expr)
			switch {
			case comparesWithNil(cond, result, true): // cond holds only when err is not nil
				succs = succs[1:]
			case comparesWithNil(cond, result, false): // cond fails only when err is not nil
				succs = succs[:1]
			}
		}
		queue = append(queue, succs...)
	}
	return dropped
}

// errorResult returns the name of the last result of a function of type fn if it is named, and nil otherwise.
func errorResult(fn *ast.FuncType) *ast.Ident {
	last := fn.Results.List[len(fn.Results.List)-1]
	if len(last.Names) == 0 {
		return nil
	}
	return last.Names[len(last.Names)-1]
}

// comparesWithNil reports whether cond compares the variable named by result with nil, using != in a chain of && if
// notNil and == in a chain of || otherwise.
func comparesWithNil(cond ast.Expr, result *ast.Ident, notNil bool) bool {
	bin, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	op, chain := token.EQL, token.LOR
	if notNil {
		op, chain = token.NEQ, token.LAND
	}
	switch bin.Op {
	case chain:
		return comparesWithNil(bin.X, result, notNil) || comparesWithNil(bin.Y, result, notNil)
	case op:
		isObj := func(e ast.Expr) bool {
			ident, ok := ast.Unparen(e).(*ast.Ident)
			return ok && ident.Obj != nil && ident.Obj == result.Obj
		}
		return (isObj(bin.X) && astutils.IsIdent(bin.Y, "nil")) || (astutils.IsIdent(bin.X, "nil") && isObj(bin.Y))
	}
	return false
}

// argsOf returns the arguments the calls of a function literal pass for expr if expr is one of its parameters, and
// expr otherwise, all without parentheses.
func argsOf(args map[*ast.Ident][]ast.Expr, expr ast.Expr) []ast.Expr {
	expr = ast.Unparen(expr)
	ident, ok := expr.(*ast.Ident)
	if !ok || ident.Obj == nil {
		return []ast.Expr{expr}
	}
	for param, values := range args {
		if param.Obj == ident.Obj {
			unparened := make([]ast.Expr, len(values))
			for i, value := range values {
				unparened[i] = ast.Unparen(value)
			}
			return unparened
		}
	}
	return []ast.Expr{expr}
}

// addLits records in lits the function literals among values assigned or declared to the variables names, and
// forgets the literal a variable held before, so that lits holds one literal per variable: the latest.
func addLits(lits map[*ast.Ident]*ast.FuncLit, names, values []ast.Expr) {
	for i, name := range names {
		ident, ok := name.(*ast.Ident)
		if !ok || ident.Obj == nil {
			continue
		}
		maps.DeleteFunc(lits, func(other *ast.Ident, _ *ast.FuncLit) bool { return other.Obj == ident.Obj })
		if len(names) != len(values) {
			continue
		}
		if lit, ok := ast.Unparen(values[i]).(*ast.FuncLit); ok {
			lits[ident] = lit
		}
	}
}

// calledLit returns the function literal fun calls, written in place or assigned to a variable, or nil.
func calledLit(lits map[*ast.Ident]*ast.FuncLit, fun ast.Expr) *ast.FuncLit {
	switch fun := ast.Unparen(fun).(type) {
	case *ast.FuncLit:
		return fun
	case *ast.Ident:
		for name, lit := range lits {
			if fun.Obj != nil && name.Obj == fun.Obj {
				return lit
			}
		}
	}
	return nil
}

// addLitArgs adds to args the argument each parameter of the function literal lit gets from a call with callArgs.
func addLitArgs(args map[*ast.Ident][]ast.Expr, lit *ast.FuncLit, callArgs []ast.Expr) {
	i := 0
	for _, field := range lit.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			return
		}
		for _, name := range field.Names {
			if i < len(callArgs) && name.Obj != nil {
				args[name] = append(args[name], callArgs[i])
			}
			i++
		}
	}
}

// checkedFinalWrites returns the methods of the calls in body that could be final writes and whose result is used,
// as in return tw.Close(): neither made as a statement or deferred, nor assigned or declared only to blank identifiers.
func checkedFinalWrites(body *ast.BlockStmt) []*ast.SelectorExpr {
	dropped := map[ast.Expr]bool{}
	var checked []*ast.SelectorExpr
	ast.Inspect(body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.ExprStmt:
			dropped[ast.Unparen(n.X)] = true
		case *ast.DeferStmt:
			dropped[n.Call] = true
		case *ast.AssignStmt:
			dropBlankValues(dropped, n.Lhs, n.Rhs)
		case *ast.ValueSpec:
			dropBlankValues(dropped, identExprs(n.Names), n.Values)
		case *ast.CallExpr:
			if sel := finalWriteMethod(n); sel != nil && !dropped[n] {
				checked = append(checked, sel)
			}
		}
		return true
	})
	return checked
}

// dropBlankValues marks as dropped the values assigned or declared when all names are blank, as in _ = gw.Close().
func dropBlankValues(dropped map[ast.Expr]bool, names, values []ast.Expr) {
	if slices.ContainsFunc(names, func(name ast.Expr) bool { return !astutils.IsIdent(name, "_") }) {
		return
	}
	for _, value := range values {
		dropped[ast.Unparen(value)] = true
	}
}

// identExprs returns idents as expressions.
func identExprs(idents []*ast.Ident) []ast.Expr {
	exprs := make([]ast.Expr, len(idents))
	for i, ident := range idents {
		exprs[i] = ident
	}
	return exprs
}

// finalWriteMethod returns the method call selects if call could be a final write by its syntax: a Close or Commit
// method call without arguments. It returns nil otherwise.
func finalWriteMethod(call *ast.CallExpr) *ast.SelectorExpr {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(call.Args) != 0 || (sel.Sel.Name != "Close" && sel.Sel.Name != "Commit") {
		return nil
	}
	return sel
}

// isReportableDefer reports whether node is a defer statement the rule could report: a deferred call that could be
// a final write, or a deferred function literal that makes one.
func isReportableDefer(node ast.Node) bool {
	d, ok := node.(*ast.DeferStmt)
	if !ok {
		return false
	}
	if lit, isLit := ast.Unparen(d.Call.Fun).(*ast.FuncLit); isLit {
		return hasFinalWriteCall(lit.Body)
	}
	return finalWriteMethod(d.Call) != nil
}

// mayDeferFinalWriteLitVar reports whether file may defer a function literal stored in a variable that makes a call
// that could be a final write, as cleanup := func() { tw.Close() }; defer cleanup(): it defers a call to a variable
// and holds such a literal.
func mayDeferFinalWriteLitVar(file *ast.File) bool {
	defersVar := astutils.SeekNode[*ast.DeferStmt](file, func(n ast.Node) bool {
		d, ok := n.(*ast.DeferStmt)
		if !ok {
			return false
		}
		ident, ok := ast.Unparen(d.Call.Fun).(*ast.Ident)
		return ok && ident.Obj != nil
	}) != nil
	return defersVar && astutils.SeekNode[*ast.FuncLit](file, func(n ast.Node) bool {
		lit, ok := n.(*ast.FuncLit)
		return ok && hasFinalWriteCall(lit.Body)
	}) != nil
}

// hasFinalWriteCall reports whether node holds a call that could be a final write.
func hasFinalWriteCall(node ast.Node) bool {
	return astutils.SeekNode[*ast.CallExpr](node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		return ok && finalWriteMethod(call) != nil
	}) != nil
}

// recvPath is a value reached from the expression root through fields, embedded ones included: a and [tw] for a.tw.
type recvPath struct {
	root   ast.Expr
	fields []string
}

// methodRecvPaths returns the paths to the values whose method sel selects: a and [tw] for a.tw.Close(), and also
// for a.Close() promoted from the embedded field tw of a.
func (f *finalWriteFinder) methodRecvPaths(sel *ast.SelectorExpr, args map[*ast.Ident][]ast.Expr) []recvPath {
	paths := f.valuePaths(sel.X, args)
	if selection, ok := f.typesInfo().Selections[sel]; ok {
		for i := range paths {
			paths[i].fields = append(paths[i].fields, embeddedFields(selection)...)
		}
	}
	return paths
}

// valuePaths returns the paths to the values expr names. It reads a parameter of a called function literal as each
// argument it gets.
func (f *finalWriteFinder) valuePaths(expr ast.Expr, args map[*ast.Ident][]ast.Expr) []recvPath {
	values := argsOf(args, expr)
	paths := make([]recvPath, 0, len(values))
	for _, value := range values {
		paths = append(paths, f.argPaths(value, args)...)
	}
	return paths
}

// argPaths returns the paths to the values expr names once argsOf has read the parameter it may be.
func (f *finalWriteFinder) argPaths(expr ast.Expr, args map[*ast.Ident][]ast.Expr) []recvPath {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return []recvPath{{root: expr}}
	}
	selection, ok := f.typesInfo().Selections[sel]
	if ok && selection.Kind() != types.FieldVal {
		return []recvPath{{root: expr}}
	}
	paths := f.valuePaths(sel.X, args)
	for i := range paths {
		if ok {
			paths[i].fields = append(paths[i].fields, embeddedFields(selection)...)
		}
		paths[i].fields = append(paths[i].fields, sel.Sel.Name)
	}
	return paths
}

// embeddedFields returns the names of the embedded fields selection goes through before its last step.
func embeddedFields(selection *types.Selection) []string {
	index := selection.Index()
	var names []string
	t := selection.Recv()
	for _, i := range index[:len(index)-1] {
		st, ok := pointee(t).Underlying().(*types.Struct)
		if !ok {
			return names
		}
		field := st.Field(i)
		names = append(names, field.Name())
		t = field.Type()
	}
	return names
}

// equal reports whether the paths p and q name the same value.
func (p recvPath) equal(q recvPath) bool {
	if !slices.Equal(p.fields, q.fields) {
		return false
	}
	if a, ok := p.root.(*ast.Ident); ok {
		b, ok := q.root.(*ast.Ident)
		return ok && a.Name == b.Name && a.Obj == b.Obj
	}
	return astutils.GoFmt(p.root) == astutils.GoFmt(q.root)
}

// returnsError reports whether the last result of a function of type fn is an error.
func returnsError(fn *ast.FuncType) bool {
	if fn.Results.NumFields() == 0 {
		return false
	}
	return astutils.IsIdent(fn.Results.List[len(fn.Results.List)-1].Type, "error")
}

// finalWriteOf returns the final write the method sel selects is, if it is one. The syntax fallback looks at value,
// the receiver sel.X stands for.
func (f *finalWriteFinder) finalWriteOf(sel *ast.SelectorExpr, value ast.Expr) (finalWrite, bool) {
	selection, ok := f.typesInfo().Selections[sel]
	if !ok {
		return f.finalWriteBySyntax(value, sel.Sel.Name)
	}
	if selection.Kind() != types.MethodVal {
		return finalWrite{}, false
	}
	// A method promoted from an embedded field, as Commit on a *sqlx.Tx, has the embedded type as receiver.
	recv := methodRecv(selection)
	return findFinalWrite(func(write finalWrite) bool {
		return write.method == sel.Sel.Name && isNamedType(recv, write.pkgPath, write.typeName)
	})
}

// finalWriteBySyntax returns the final write method on recv is, telling the receiver's type from the call that
// defined it: one of the constructors or begins of a finalWrite.
func (f *finalWriteFinder) finalWriteBySyntax(recv ast.Expr, method string) (finalWrite, bool) {
	call, withOthers := definingCall(recv)
	if call == nil {
		return finalWrite{}, false
	}
	fun, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return finalWrite{}, false
	}
	if pkg, ok := fun.X.(*ast.Ident); ok {
		if path, isImport := f.imports[pkg.Name]; isImport {
			return findFinalWrite(func(write finalWrite) bool {
				return write.pkgPath == path && write.method == method && slices.Contains(write.constructors, fun.Sel.Name)
			})
		}
	}
	return findFinalWrite(func(write finalWrite) bool {
		withErr, ok := write.begins[fun.Sel.Name]
		return ok && withErr == withOthers && write.method == method
	})
}

// findFinalWrite returns the first final write that matches.
func findFinalWrite(match func(finalWrite) bool) (finalWrite, bool) {
	i := slices.IndexFunc(finalWrites, match)
	if i < 0 {
		return finalWrite{}, false
	}
	return finalWrites[i], true
}

// definingCall returns the call whose value defines the local variable expr names, and whether the call's other
// results define other variables, as err in tx, err := db.Begin(). It returns nil if expr is not such a variable.
func definingCall(expr ast.Expr) (*ast.CallExpr, bool) {
	ident, ok := expr.(*ast.Ident)
	if !ok || ident.Obj == nil {
		return nil, false
	}
	var names, values []ast.Expr
	switch decl := ident.Obj.Decl.(type) {
	case *ast.AssignStmt:
		if decl.Tok != token.DEFINE {
			return nil, false
		}
		names, values = decl.Lhs, decl.Rhs
	case *ast.ValueSpec:
		names, values = identExprs(decl.Names), decl.Values
	default:
		return nil, false
	}
	i := slices.IndexFunc(names, func(name ast.Expr) bool {
		named, ok := name.(*ast.Ident)
		return ok && named.Obj == ident.Obj
	})
	switch {
	case i < 0:
		return nil, false
	case len(values) == len(names):
		call, _ := ast.Unparen(values[i]).(*ast.CallExpr)
		return call, false
	case len(values) == 1 && i == 0:
		// The names outnumber the values here, so the call's other results define the other names.
		call, _ := ast.Unparen(values[0]).(*ast.CallExpr)
		return call, true
	}
	return nil, false
}

// typesInfo returns the package's type information, type-checking the package on first use. The information may be
// partial: imports outside the standard library are not resolved.
func (f *finalWriteFinder) typesInfo() *types.Info {
	if f.info == nil {
		_ = f.file.Pkg.TypeCheck() // errors leave partial information, which is still used
		f.info = f.file.Pkg.TypesInfo()
	}
	return f.info
}
