package rule

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/cfg"

	"github.com/mgechev/revive/internal/astutils"
	"github.com/mgechev/revive/lint"
)

// RetryRequestBodyRule spots a retry that sends the same [net/http.Request] again without giving it a fresh body.
// The first send reads the body to the end, so the retry sends an empty body, or fails with
// "http: ContentLength=N with Body length 0".
//
// It asks type information what the syntax cannot settle: whether a variable is an *http.Request, whether Do is
// the method of [net/http.Client], and which function a method call reaches. It type-checks a package only the
// first time one of these questions comes up, and stays silent where the type information is missing.
type RetryRequestBodyRule struct{}

// retryBodyCalleeDepth bounds the chain of callees inspected for a use of the request's body.
const retryBodyCalleeDepth = 3

// retryBodyCopyDepth bounds the chain of Clone and WithContext copies followed back to the request they copy.
const retryBodyCopyDepth = 3

// Apply applies the rule to given file.
func (*RetryRequestBodyRule) Apply(file *lint.File, _ lint.Arguments) []lint.Failure {
	// Most files send no request: skip the per-function walks for them. A file need not import net/http to send one:
	// the request can come from a helper, and the client from a field declared in another file.
	if astutils.SeekNode[*ast.CallExpr](file.AST, func(node ast.Node) bool { return sentRequest(node) != nil }) == nil {
		return nil
	}
	finder := &retryBodyFinder{file: file, imports: astutils.ImportPathsByName(file.AST)}
	for _, decl := range file.AST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		// A benchmark sends one request over and over, as often as not to a fake transport, which never reads the body.
		if file.IsTest() && strings.HasPrefix(fn.Name.Name, "Benchmark") {
			continue
		}
		finder.checkBody(fn, fn, fn.Body)
	}
	return finder.failures
}

// Name returns the rule name.
func (*RetryRequestBodyRule) Name() string {
	return "retry-request-body"
}

type retryBodyFinder struct {
	file     *lint.File
	info     *types.Info       // the package's type information once typesInfo has loaded it
	imports  map[string]string // import paths by the name the file uses for them
	decls    map[string][]*ast.FuncDecl
	failures []lint.Failure
}

type requestVar = leakChannel

// requestSend is a call that sends a request: a RoundTrip or Do call, or a recursive call that passes the request on.
type requestSend struct {
	call      *ast.CallExpr
	recursive bool
}

// checkBody reports the sends in body, the body of decl or, if decl is nil, of a function literal in outer, that send
// a request again after an earlier send read its body. It then checks the function literals in body.
func (f *retryBodyFinder) checkBody(outer, decl *ast.FuncDecl, body *ast.BlockStmt) {
	sends := map[requestVar][]requestSend{}
	var reqs []requestVar                   // the keys of sends, in the order of the source
	copies := map[requestVar][]requestVar{} // the keys of sends, with the copies of them that body sends
	var lits []*ast.FuncLit
	direct := false // whether body sends a request with RoundTrip or Do: a retry needs a first such send
	add := func(req requestVar, send requestSend) {
		if _, ok := sends[req]; !ok {
			reqs = append(reqs, req)
		}
		sends[req] = append(sends[req], send)
	}
	ast.Inspect(body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			lits = append(lits, n)
			return false // checked on its own, below
		case *ast.CallExpr:
			if arg := sentRequest(n); arg != nil {
				direct = true
				root := copiedRequest(arg.Obj)
				add(root, requestSend{call: n})
				if !slices.Contains(copies[root], arg.Obj) {
					copies[root] = append(copies[root], arg.Obj)
				}
			}
			for _, req := range resentParams(decl, n) {
				add(req, requestSend{call: n, recursive: true})
			}
		}
		return true
	})
	if direct {
		flow := newLeakFlow(body, func(call *ast.CallExpr) bool { return !isBuiltin(call.Fun, "panic") })
		guards := counterGuards(body)
		for _, req := range reqs {
			f.checkRequest(flow, outer, req, sends[req], copies[req], guards)
		}
	}
	for _, lit := range lits {
		f.checkBody(outer, nil, lit.Body)
	}
}

// checkRequest reports the retries among the sends of req, or of copies, the copies of req the sends send: a send in
// a loop that can run it again, or a recursive call, that can run after an earlier RoundTrip or Do call sent req, with
// no fresh body in between, other than in one of guards that holds after the loop sent req once. Two sends in a row
// are left out: they are as often a test that sends a request twice to a fake transport, which never reads the body.
// It settles the syntax and the control flow first, and asks type information last.
func (f *retryBodyFinder) checkRequest(flow *leakFlow, outer *ast.FuncDecl, req requestVar, sends []requestSend,
	copies []requestVar, guards map[ast.Expr]counterGuard,
) {
	reqs := append([]requestVar{req}, copies...)
	bodyVars := valueIdents(definingValue(req), req)
	type resend struct{ first, again requestSend }
	var resends []resend
	for _, first := range sends {
		if first.recursive {
			continue
		}
		avoid := func(p flowPoint) bool {
			return renews(p, reqs, bodyVars) || guardRenews(p, guards, first.call, reqs, bodyVars)
		}
		from := flow.pointOf(first.call)
		from.index++
		for _, again := range sends {
			to := flow.pointOf(again.call)
			if (again.recursive || to.repeats()) && from.reaches(atPoint(to), avoid) {
				resends = append(resends, resend{first, again})
			}
		}
	}
	if len(resends) == 0 || f.mayHaveNoBody(req, outer.Body) {
		return
	}
	arg := sentRequest(resends[0].first.call)
	if !f.isRequest(arg) || f.usesBody(outer.Body, reqs, outer, 0) {
		return
	}
	isSend := func(send requestSend) bool { return send.recursive || f.isSend(send.call) }
	reported := map[*ast.CallExpr]bool{}
	for _, r := range resends {
		if !reported[r.again.call] && isSend(r.first) && isSend(r.again) {
			reported[r.again.call] = true
			f.report(r.again.call, arg.Name)
		}
	}
}

func (f *retryBodyFinder) report(call *ast.CallExpr, name string) {
	f.failures = append(f.failures, lint.Failure{
		Confidence: 0.8,
		Failure: fmt.Sprintf("%s sends %s again, but an earlier send read its body to the end: "+
			"take a fresh body from %s.GetBody before the retry, or retry only requests without a body",
			astutils.GoFmt(call.Fun), name, name),
		Node:     call,
		Category: lint.FailureCategoryLogic,
	})
}

// sentRequest returns the request variable node sends, if node is a call of the form x.RoundTrip(req) or x.Do(req),
// or nil. Whether x is a round tripper or an [net/http.Client] is left to isSend.
func sentRequest(node ast.Node) *ast.Ident {
	call, ok := node.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "RoundTrip" && sel.Sel.Name != "Do") {
		return nil
	}
	arg, ok := call.Args[0].(*ast.Ident)
	if !ok || arg.Obj == nil || arg.Obj.Kind != ast.Var {
		return nil
	}
	return arg
}

// resentParams returns the parameters of decl that call, if it is a recursive call of decl, passes on in their place.
func resentParams(decl *ast.FuncDecl, call *ast.CallExpr) []requestVar {
	if decl == nil || !callsItself(decl, call) {
		return nil
	}
	params := fieldIdents(decl.Type.Params)
	var resent []requestVar
	for i, arg := range call.Args {
		if i < len(params) && params[i] != nil && isIdentOf(arg, params[i].Obj) {
			resent = append(resent, params[i].Obj)
		}
	}
	return resent
}

// callsItself reports whether call is a call of decl from its own body: f(...) for a function, r.f(...) for a method
// whose receiver is r.
func callsItself(decl *ast.FuncDecl, call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return decl.Recv == nil && fun.Name == decl.Name.Name && (fun.Obj == nil || fun.Obj.Decl == decl)
	case *ast.SelectorExpr:
		if decl.Recv == nil || fun.Sel.Name != decl.Name.Name {
			return false
		}
		recv := fieldIdents(decl.Recv)
		return len(recv) == 1 && recv[0] != nil && isIdentOf(fun.X, recv[0].Obj)
	}
	return false
}

// fieldIdents returns the names of the fields in list, in order, with nil for an unnamed field.
func fieldIdents(list *ast.FieldList) []*ast.Ident {
	if list == nil {
		return nil
	}
	var idents []*ast.Ident
	for _, field := range list.List {
		if len(field.Names) == 0 {
			idents = append(idents, nil)
		}
		idents = append(idents, field.Names...)
	}
	return idents
}

// renews reports whether the code at p gives reqs, a request and its copies, a fresh body or makes one of them another
// request: it assigns one of reqs, or what it points to, other than with a copy of one of reqs, declares one so, passes
// its address on, calls a function literal that assigns it, rewinds with Seek one of bodyVars, the variables the value
// defining the request reads, or starts an iteration of a range loop that assigns one of reqs.
func renews(p flowPoint, reqs, bodyVars []requestVar) bool {
	if p.index == len(p.block.Nodes) {
		rangeStmt, ok := p.block.Stmt.(*ast.RangeStmt)
		return ok && p.block.Kind == cfg.KindRangeLoop && (isIdentIn(rangeStmt.Key, reqs) || isIdentIn(rangeStmt.Value, reqs))
	}
	return renewsNode(p.block.Nodes[p.index], reqs, bodyVars)
}

// renewsNode reports whether node gives reqs a fresh body or makes one of them another request, as renews tells.
func renewsNode(root ast.Node, reqs, bodyVars []requestVar) bool {
	return astutils.SeekNode[ast.Node](root, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			return assignsRequest(n, reqs)
		case *ast.ValueSpec:
			for i, name := range n.Names {
				if slices.Contains(reqs, name.Obj) && (len(n.Values) != len(n.Names) || !isCopyOf(n.Values[i], reqs)) {
					return true
				}
			}
			return false
		case *ast.UnaryExpr:
			return n.Op == token.AND && isIdentIn(n.X, reqs)
		case *ast.CallExpr:
			if fun, ok := n.Fun.(*ast.Ident); ok && fun.Obj != nil && fun.Obj.Kind == ast.Var {
				lit, ok := definingValue(fun.Obj).(*ast.FuncLit)
				return ok && astutils.SeekNode[*ast.AssignStmt](lit.Body, func(node ast.Node) bool {
					assign, ok := node.(*ast.AssignStmt)
					return ok && assignsRequest(assign, reqs)
				}) != nil
			}
			sel, ok := n.Fun.(*ast.SelectorExpr)
			return ok && sel.Sel.Name == "Seek" && astutils.SeekNode[*ast.Ident](sel.X, func(node ast.Node) bool {
				ident, ok := node.(*ast.Ident)
				return ok && ident.Obj != nil && slices.Contains(bodyVars, ident.Obj)
			}) != nil
		}
		return false
	}) != nil
}

// counterGuard is an if statement in a loop whose condition holds on every iteration after the first, as
// if attempt > 0 in for attempt := 0; attempt < n; attempt++.
type counterGuard struct {
	loop *ast.BlockStmt // the body of the loop
	body *ast.BlockStmt // the body of the if statement
}

// counterGuards returns the counterGuards in body, by their condition as the control-flow graph holds it.
func counterGuards(body *ast.BlockStmt) map[ast.Expr]counterGuard {
	guards := map[ast.Expr]counterGuard{}
	ast.Inspect(body, func(node ast.Node) bool {
		var count loopCount
		var loop *ast.BlockStmt
		switch n := node.(type) {
		case *ast.ForStmt:
			count = countOf(n)
			loop = n.Body
		case *ast.RangeStmt:
			if key, ok := n.Key.(*ast.Ident); ok {
				count.counter = key.Obj
			}
			loop = n.Body
		}
		if count.counter == nil {
			return true
		}
		ast.Inspect(loop, func(node ast.Node) bool {
			if stmt, ok := node.(*ast.IfStmt); ok && count.passed(stmt.Cond) {
				guards[ast.Unparen(stmt.Cond)] = counterGuard{loop: loop, body: stmt.Body}
			}
			_, isLit := node.(*ast.FuncLit)
			return !isLit
		})
		return true
	})
	return guards
}

// loopCount is the counter of a loop, which starts at start and grows by one on each iteration.
type loopCount struct {
	counter requestVar
	start   int64
}

// countOf returns the counter of loop, as attempt from 0 in for attempt := 0; attempt < n; attempt++, or a zero
// loopCount.
func countOf(loop *ast.ForStmt) loopCount {
	init, ok := loop.Init.(*ast.AssignStmt)
	if !ok || len(init.Lhs) != 1 || len(init.Rhs) != 1 {
		return loopCount{}
	}
	post, ok := loop.Post.(*ast.IncDecStmt)
	if !ok || post.Tok != token.INC {
		return loopCount{}
	}
	ident, ok := init.Lhs[0].(*ast.Ident)
	start, isInt := intLiteral(init.Rhs[0])
	if !ok || !isInt || ident.Obj == nil || !isIdentOf(post.X, ident.Obj) {
		return loopCount{}
	}
	return loopCount{counter: ident.Obj, start: start}
}

// passed reports whether cond holds once the counter has grown past its start: counter > start, counter != start,
// counter >= start+1, or the same with the operands swapped.
func (count loopCount) passed(cond ast.Expr) bool {
	counter, start := count.counter, count.start
	bin, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	op, x, y := bin.Op, bin.X, bin.Y
	if !isIdentOf(x, counter) {
		x, y = y, x
		switch op {
		case token.LSS:
			op = token.GTR
		case token.LEQ:
			op = token.GEQ
		case token.GTR, token.GEQ:
			return false
		}
	}
	n, ok := intLiteral(y)
	if !ok || !isIdentOf(x, counter) {
		return false
	}
	switch op {
	case token.GTR, token.NEQ:
		return n == start
	case token.GEQ:
		return n == start+1
	}
	return false
}

func intLiteral(expr ast.Expr) (int64, bool) {
	lit, ok := ast.Unparen(expr).(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	n, err := strconv.ParseInt(lit.Value, 0, 64)
	return n, err == nil
}

// guardRenews reports whether p is the condition of one of guards in the loop that holds first, a send, and the
// guard renews reqs in a statement of its own: once the loop has sent the request, every later iteration renews it.
func guardRenews(p flowPoint, guards map[ast.Expr]counterGuard, first ast.Node, reqs, bodyVars []requestVar) bool {
	if p.index == len(p.block.Nodes) {
		return false
	}
	cond, ok := p.block.Nodes[p.index].(ast.Expr)
	if !ok {
		return false
	}
	guard, ok := guards[cond]
	return ok && nodeContains(guard.loop, first) && slices.ContainsFunc(guard.body.List, func(stmt ast.Stmt) bool {
		switch stmt.(type) {
		case *ast.AssignStmt, *ast.DeclStmt, *ast.ExprStmt:
			return renewsNode(stmt, reqs, bodyVars)
		}
		return false
	})
}

// assignsRequest reports whether assign assigns one of reqs, or what it points to, other than with a copy of one of reqs.
func assignsRequest(assign *ast.AssignStmt, reqs []requestVar) bool {
	for i, lhs := range assign.Lhs {
		if star, ok := lhs.(*ast.StarExpr); ok {
			lhs = star.X
		}
		if isIdentIn(ast.Unparen(lhs), reqs) && (len(assign.Rhs) != len(assign.Lhs) || !isCopyOf(assign.Rhs[i], reqs)) {
			return true
		}
	}
	return false
}

// isCopyOf reports whether expr is req.Clone(...) or req.WithContext(...), with req one of reqs: the copy shares the
// body of req.
func isCopyOf(expr ast.Expr, reqs []requestVar) bool {
	from := copySource(expr)
	return from != nil && slices.Contains(reqs, from)
}

// copySource returns req if expr is req.Clone(...) or req.WithContext(...), or nil.
func copySource(expr ast.Expr) requestVar {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Clone" && sel.Sel.Name != "WithContext") {
		return nil
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Obj == nil || ident.Obj.Kind != ast.Var {
		return nil
	}
	return ident.Obj
}

// copiedRequest returns the request req is defined as a copy of, as in r := req.Clone(ctx), followed through copies of
// copies, or req itself: a copy shares the body of the request.
func copiedRequest(req requestVar) requestVar {
	for range retryBodyCopyDepth {
		from := copySource(definingValue(req))
		if from == nil || from == req {
			break
		}
		req = from
	}
	return req
}

func isIdentIn(expr ast.Expr, objs []requestVar) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Obj != nil && slices.Contains(objs, ident.Obj)
}

func isIdentOf(expr ast.Expr, obj requestVar) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Obj != nil && ident.Obj == obj
}

// definingValue returns the value that defines obj in its declaration, or nil: for req, err := http.NewRequest(...),
// the call.
func definingValue(obj requestVar) ast.Expr {
	switch decl := obj.Decl.(type) {
	case *ast.AssignStmt:
		return valueFor(obj, decl.Lhs, decl.Rhs)
	case *ast.ValueSpec:
		return valueFor(obj, identExprs(decl.Names), decl.Values)
	}
	return nil
}

// valueFor returns the value of values that names, the left side of an assignment or declaration, give obj, or nil.
func valueFor(obj requestVar, names, values []ast.Expr) ast.Expr {
	i := slices.IndexFunc(names, func(name ast.Expr) bool { return isIdentOf(name, obj) })
	switch {
	case i < 0:
		return nil
	case len(values) == len(names):
		return values[i]
	case len(values) == 1 && i == 0:
		return values[0] // the first result of a call
	}
	return nil
}

// declaredType returns the type obj is declared with, as *http.Request in func(req *http.Request), or nil.
func declaredType(obj requestVar) ast.Expr {
	switch decl := obj.Decl.(type) {
	case *ast.Field:
		return decl.Type
	case *ast.ValueSpec:
		return decl.Type
	}
	return nil
}

// valueIdents returns the variables that value reads, other than req.
func valueIdents(value ast.Expr, req requestVar) []requestVar {
	var vars []requestVar
	if value == nil {
		return nil
	}
	ast.Inspect(value, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok && ident.Obj != nil && ident.Obj != req && ident.Obj.Kind == ast.Var {
			vars = append(vars, ident.Obj)
		}
		return true
	})
	return vars
}

// requestBuilders are the functions that build a request, with the index of their method and body arguments.
var requestBuilders = map[string]map[string]int{
	"net/http":          {"NewRequest": 0, "NewRequestWithContext": 1},
	"net/http/httptest": {"NewRequest": 0, "NewRequestWithContext": 1},
}

// requestBuilder returns value and the index of its method argument, if value is a call to one of requestBuilders.
// Its body argument is two after the method.
func (f *retryBodyFinder) requestBuilder(value ast.Expr) (*ast.CallExpr, int, bool) {
	call, ok := value.(*ast.CallExpr)
	if !ok {
		return nil, 0, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, 0, false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Obj != nil {
		return nil, 0, false
	}
	i, ok := requestBuilders[f.imports[pkg.Name]][sel.Sel.Name]
	if !ok || len(call.Args) != i+3 {
		return nil, 0, false
	}
	return call, i, true
}

// mayHaveNoBody reports whether body, the function that holds req, builds req with no body, or for a GET or HEAD,
// where it defines req or assigns it later, as in var req *http.Request: a retry then sends the same empty body again.
func (f *retryBodyFinder) mayHaveNoBody(req requestVar, body *ast.BlockStmt) bool {
	if f.isBodiless(definingValue(req)) {
		return true
	}
	return astutils.SeekNode[*ast.AssignStmt](body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok {
			return false
		}
		value := valueFor(req, assign.Lhs, assign.Rhs)
		return value != nil && copySource(value) == nil && f.isBodiless(value)
	}) != nil
}

// isBodiless reports whether value builds a request with no body, or for a GET or HEAD.
func (f *retryBodyFinder) isBodiless(value ast.Expr) bool {
	if call, method, ok := f.requestBuilder(value); ok {
		return f.isNoBody(call.Args[method+2]) || f.isBodilessMethod(call.Args[method])
	}
	if call, ok := value.(*ast.CallExpr); ok {
		// A request built by a helper, as by a.newRequest("GET", url, nil), may lack a body when an argument is
		// nil, http.NoBody, or a GET or HEAD method.
		return slices.ContainsFunc(call.Args, func(arg ast.Expr) bool { return f.isNoBody(arg) || f.isBodilessMethod(arg) })
	}
	composite := f.httpLiteral(addressed(value), "Request")
	if composite == nil {
		return false
	}
	for _, elt := range composite.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok && astutils.IsIdent(kv.Key, "Body") {
			return f.isNoBody(kv.Value)
		}
	}
	return true
}

func (f *retryBodyFinder) isNoBody(expr ast.Expr) bool {
	return isBuiltin(expr, "nil") || f.isHTTPName(expr, "NoBody")
}

func (f *retryBodyFinder) isBodilessMethod(expr ast.Expr) bool {
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		method, err := strconv.Unquote(lit.Value)
		return err == nil && (method == "GET" || method == "HEAD")
	}
	return f.isHTTPName(expr, "MethodGet") || f.isHTTPName(expr, "MethodHead")
}

// isHTTPName reports whether expr is http.name, with http any name the file gives package net/http.
func (f *retryBodyFinder) isHTTPName(expr ast.Expr, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Obj == nil && f.imports[pkg.Name] == "net/http"
}

// httpLiteral returns expr if it is a composite literal http.name{...}, or nil.
func (f *retryBodyFinder) httpLiteral(expr ast.Expr, name string) *ast.CompositeLit {
	composite, ok := expr.(*ast.CompositeLit)
	if !ok || !f.isHTTPName(composite.Type, name) {
		return nil
	}
	return composite
}

// addressed returns x if expr is &x, or nil.
func addressed(expr ast.Expr) ast.Expr {
	if addr, ok := ast.Unparen(expr).(*ast.UnaryExpr); ok && addr.Op == token.AND {
		return addr.X
	}
	return nil
}

// isHTTPPointer reports whether expr is *http.name.
func (f *retryBodyFinder) isHTTPPointer(expr ast.Expr, name string) bool {
	star, ok := expr.(*ast.StarExpr)
	return ok && f.isHTTPName(star.X, name)
}

// isRequest reports whether arg is an *http.Request: declared as one, defined by one of requestBuilders or as
// &http.Request{...}, or so typed.
func (f *retryBodyFinder) isRequest(arg *ast.Ident) bool {
	if f.isHTTPPointer(declaredType(arg.Obj), "Request") {
		return true
	}
	value := definingValue(arg.Obj)
	if _, _, ok := f.requestBuilder(value); ok || f.httpLiteral(addressed(value), "Request") != nil {
		return true
	}
	return astutils.IsPointerToPkgDotType(types.Unalias(f.typesInfo().TypeOf(arg)), "net/http", "Request")
}

// isSend reports whether call, a call of the form x.RoundTrip(req) or x.Do(req), sends a request: any RoundTrip
// call does, a Do call only on an [net/http.Client].
func (f *retryBodyFinder) isSend(call *ast.CallExpr) bool {
	sel, _ := call.Fun.(*ast.SelectorExpr)
	if sel.Sel.Name == "RoundTrip" {
		return true
	}
	if f.isHTTPName(sel.X, "DefaultClient") {
		return true
	}
	if client, ok := sel.X.(*ast.Ident); ok && client.Obj != nil {
		typ := declaredType(client.Obj)
		if f.isHTTPName(typ, "Client") || f.isHTTPPointer(typ, "Client") {
			return true
		}
		value := ast.Unparen(definingValue(client.Obj))
		if f.httpLiteral(cmp.Or(addressed(value), value), "Client") != nil {
			return true
		}
	}
	selection, ok := f.typesInfo().Selections[sel]
	return ok && selection.Kind() == types.MethodVal && isNamedType(methodRecv(selection), "net/http", "Client")
}

// usesBody reports whether root, the body of fn, may renew or check the body of reqs, a request and its copies, or the
// method or length that tell whether it has one. It reads req.Body or req.GetBody, tests req.Method or
// req.ContentLength outside a call statement, which only logs them, or passes req to a function that may do so: one of
// another package, or one of the package that does, at most retryBodyCalleeDepth calls deep.
func (f *retryBodyFinder) usesBody(root ast.Node, reqs []requestVar, fn *ast.FuncDecl, depth int) bool {
	logged := map[*ast.SelectorExpr]bool{}
	ast.Inspect(root, func(node ast.Node) bool {
		if stmt, ok := node.(*ast.ExprStmt); ok {
			ast.Inspect(stmt, func(node ast.Node) bool {
				if sel, ok := node.(*ast.SelectorExpr); ok {
					logged[sel] = true
				}
				_, isLit := node.(*ast.FuncLit)
				return !isLit
			})
		}
		return true
	})
	return astutils.SeekNode[ast.Node](root, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.SelectorExpr:
			if !isIdentIn(n.X, reqs) {
				return false
			}
			switch n.Sel.Name {
			case "Body", "GetBody":
				return true
			case "Method", "ContentLength":
				return !logged[n]
			}
		case *ast.CallExpr:
			return f.passesOn(n, reqs, fn, depth)
		}
		return false
	}) != nil
}

// passesOn reports whether call passes one of reqs to a function that may renew or check its body, other than a send:
// x.RoundTrip(req), x.Do(req) or a recursive call of fn.
func (f *retryBodyFinder) passesOn(call *ast.CallExpr, reqs []requestVar, fn *ast.FuncDecl, depth int) bool {
	i := slices.IndexFunc(call.Args, func(arg ast.Expr) bool { return isIdentIn(arg, reqs) })
	if i < 0 || sentRequest(call) != nil || callsItself(fn, call) {
		return false
	}
	callee := f.callee(call)
	if callee == nil || depth >= retryBodyCalleeDepth {
		return true
	}
	params := fieldIdents(callee.Type.Params)
	if i >= len(params) {
		return true // a variadic parameter
	}
	param := params[i]
	if param == nil || param.Name == "_" || param.Obj == nil {
		return false
	}
	return f.usesBody(callee.Body, []requestVar{param.Obj}, callee, depth+1)
}

// callee returns the function of the package that call reaches, or nil.
func (f *retryBodyFinder) callee(call *ast.CallExpr) *ast.FuncDecl {
	if f.decls == nil {
		f.decls = packageFuncDecls(f.file)
	}
	var match *ast.FuncDecl
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		// The syntax is exact for a plain call: a local variable can shadow a package function of the same name.
		if fun.Obj != nil && fun.Obj.Kind != ast.Fun {
			return nil
		}
		match = singleFunc(f.decls[fun.Name])
	case *ast.SelectorExpr:
		if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Obj == nil && f.imports[pkg.Name] != "" {
			return nil // a function of another package, as in log.Printf("%v", req)
		}
		// A method: only types tell which one, as in c.retryable(req).
		info := f.typesInfo()
		obj, ok := info.Uses[fun.Sel].(*types.Func)
		if !ok {
			return nil
		}
		origin := obj.Origin()
		i := slices.IndexFunc(f.decls[fun.Sel.Name], func(decl *ast.FuncDecl) bool { return info.Defs[decl.Name] == origin })
		if i >= 0 {
			match = f.decls[fun.Sel.Name][i]
		}
	}
	if match == nil || match.Body == nil {
		return nil
	}
	return match
}

// typesInfo returns the package's type information, type-checking the package on first use. The information may be
// partial: imports outside the standard library are not resolved.
func (f *retryBodyFinder) typesInfo() *types.Info {
	if f.info == nil {
		_ = f.file.Pkg.TypeCheck() // errors leave partial information, which is still used
		f.info = f.file.Pkg.TypesInfo()
	}
	return f.info
}
