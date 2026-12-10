package rule

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/cfg"

	"github.com/mgechev/revive/internal/astutils"
	"github.com/mgechev/revive/internal/typeparams"
	"github.com/mgechev/revive/lint"
)

// GoroutineLeakRule spots goroutines that can block forever sending on a local unbuffered channel
// after the function that started them stopped receiving from it.
//
// It asks type information what the syntax cannot settle: which function a call reaches, whether a make call makes
// an unbuffered channel, which calls exit the process, and whether a Wait method is [sync.WaitGroup.Wait].
// It type-checks a package only the first time one of these questions comes up, and falls back to the syntax
// where the type information is missing.
type GoroutineLeakRule struct{}

const goroutineLeakCalleeDepth = 3

// Apply applies the rule to given file.
func (*GoroutineLeakRule) Apply(file *lint.File, _ lint.Arguments) []lint.Failure {
	// Most files start no goroutine: skip the per-function walks for them.
	if astutils.SeekNode[*ast.GoStmt](file.AST, isNode[*ast.GoStmt]) == nil {
		return nil
	}
	finder := &goroutineLeakFinder{
		file:     file,
		imports:  importPathsByName(file.AST),
		waits:    map[*ast.CallExpr]bool{},
		reported: map[*ast.GoStmt]bool{},
	}
	ast.Inspect(file.AST, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncDecl:
			if n.Body != nil {
				// Returning from main ends the process: the goroutines it leaves blocked end with it.
				finder.checkBody(n.Body, file.AST.Name.Name == "main" && n.Name.Name == "main" && n.Recv == nil)
			}
		case *ast.FuncLit:
			finder.checkBody(n.Body, false)
		}
		return true
	})
	return finder.failures
}

// Name returns the rule name.
func (*GoroutineLeakRule) Name() string {
	return "goroutine-leak"
}

type goroutineLeakFinder struct {
	file     *lint.File
	info     *types.Info       // the package's type information once typesInfo has loaded it
	imports  map[string]string // import paths by the name the file uses for them
	decls    map[string][]*ast.FuncDecl
	declsAt  map[token.Pos]*ast.FuncDecl // the functions in decls by the position of their name
	callees  []*ast.FuncDecl             // the chain of callees sendsOn is inspecting, at most goroutineLeakCalleeDepth long
	isMain   bool                        // whether the body being checked is func main, whose return exits the process
	waits    map[*ast.CallExpr]bool      // whether a call in a spawned function literal waits, by mayBeWaitGroupWait
	reported map[*ast.GoStmt]bool
	failures []lint.Failure
}

type leakMake struct {
	channel leakChannel
	node    ast.Node
}

//nolint:staticcheck // TODO: ast.Object is deprecated
type leakChannel = *ast.Object

func (f *goroutineLeakFinder) checkBody(body *ast.BlockStmt, isMain bool) {
	f.isMain = isMain
	// makes holds the variables defined by a make call, and their values: only the channels among them are kept,
	// once the body turns out to start a goroutine.
	type definedByMake struct {
		leakMake

		value *ast.CallExpr
	}
	var makes []definedByMake
	addMake := func(name *ast.Ident, value ast.Expr, node ast.Node) {
		if call, ok := value.(*ast.CallExpr); ok && name.Obj != nil && astutils.IsIdent(call.Fun, "make") {
			makes = append(makes, definedByMake{leakMake{channel: name.Obj, node: node}, call})
		}
	}
	var spawns []*ast.GoStmt
	var selects []*ast.SelectStmt
	ast.Inspect(body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false // Apply checks its body on its own.
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE || len(n.Lhs) != len(n.Rhs) {
				break
			}
			for i, lhs := range n.Lhs {
				if ident, ok := lhs.(*ast.Ident); ok {
					addMake(ident, n.Rhs[i], n)
				}
			}
		case *ast.ValueSpec:
			if len(n.Names) != len(n.Values) {
				break
			}
			for i, name := range n.Names {
				addMake(name, n.Values[i], n)
			}
		case *ast.GoStmt:
			spawns = append(spawns, n)
		case *ast.SelectStmt:
			selects = append(selects, n)
		}
		return true
	})
	if len(spawns) == 0 {
		return
	}
	var channels []leakMake
	for _, made := range makes {
		if f.isUnbufferedMake(made.value) {
			channels = append(channels, made.leakMake)
		}
	}
	if len(channels) == 0 {
		return
	}
	var flow *leakFlow // built only once a channel has senders
	for _, made := range channels {
		senders := slices.DeleteFunc(slices.Clone(spawns), func(spawn *ast.GoStmt) bool { return !f.spawnSends(spawn, made.channel) })
		if len(senders) == 0 {
			continue
		}
		if flow == nil {
			flow = newLeakFlow(body, f.mayReturn)
		}
		f.checkChannel(flow, body, made, senders, spawns, selects)
	}
}

func (f *goroutineLeakFinder) checkChannel(flow *leakFlow, body *ast.BlockStmt, made leakMake, senders, spawns []*ast.GoStmt, selects []*ast.SelectStmt) {
	channel := made.channel
	receives, escapes := channelUses(body, made, senders)
	if escapes {
		return
	}
	chanSelects := slices.DeleteFunc(slices.Clone(selects), func(sel *ast.SelectStmt) bool { return !receivesFrom(sel, channel) })
	if len(chanSelects) == 0 {
		f.checkLoopSenders(flow, made, senders, receives)
		return
	}
	var plainReceivePoints []flowPoint // where the function receives from channel outside selects
	for _, receive := range receives {
		plainReceivePoints = append(plainReceivePoints, flow.pointOf(receive))
	}
	receivePoints := slices.Clone(plainReceivePoints) // selects included
	for _, sel := range chanSelects {
		receivePoints = append(receivePoints, flow.selectPoint(sel))
	}
	receivedBefore := func(p flowPoint) bool { return slices.Contains(plainReceivePoints, p) }
	sendsOnce := make(map[*ast.GoStmt]bool, len(senders))
	for _, sender := range senders {
		sendsOnce[sender] = f.sendsOnce(sender, channel)
	}
	for _, sel := range chanSelects {
		selAt := flow.selectPoint(sel)
		// A sender whose every path to sel passes a plain receive has had its value taken before sel,
		// unless it can send more than once.
		started := slices.DeleteFunc(slices.Clone(senders), func(sender *ast.GoStmt) bool {
			stop := receivedBefore
			if !sendsOnce[sender] {
				stop = nil
			}
			return !flow.after(sender).reaches(atPoint(selAt), stop)
		})
		if len(started) == 0 {
			continue
		}
		// signaledBySenders reports whether a receive from other means every started sender has finished
		// or sent on other instead of channel.
		signaledBySenders := func(other leakChannel) bool {
			if slices.ContainsFunc(spawns, func(spawn *ast.GoStmt) bool { return f.signalsAfterWait(spawn, other) }) {
				return true
			}
			// One receive from other shows that one goroutine finished: not all those started before sel,
			// nor all those a sender that can run again before sel starts.
			sender := started[0]
			if len(started) > 1 || flow.after(sender).reaches(atPoint(flow.points[sender]), atPoint(selAt)) {
				return false
			}
			return closesOnExit(sender, other) ||
				((f.spawnSignals(sender, other) || closesSomewhere(sender, other)) && f.signalEnds(sender, channel, other))
		}
		// A receive that can run after the clause, other than sel itself, takes what the senders send.
		receivesLater := func(p flowPoint) bool { return p != selAt && slices.Contains(receivePoints, p) }
		clauses := f.abandoningClauses(flow, sel, made, signaledBySenders)
		i := slices.IndexFunc(clauses, func(clause *ast.CommClause) bool {
			return !flow.clauseStart(sel, clause).reaches(receivesLater, atPoint(selAt))
		})
		if i < 0 {
			continue
		}
		abandoning := clauses[i]
		// A buffer of 1 frees a single send: name the size when several senders start once each before sel
		// and each sends once, and ask for room for every sender when a loop starts them on one channel before sel.
		madeAt := flow.points[made.node]
		fix := "make " + channel.Name + " buffered"
		if slices.ContainsFunc(started, func(sender *ast.GoStmt) bool {
			return flow.after(sender).reaches(atPoint(flow.points[sender]), func(p flowPoint) bool { return p == selAt || p == madeAt })
		}) {
			fix = "give " + channel.Name + " a buffer with room for every goroutine the loop starts"
		} else if len(started) > 1 && !slices.ContainsFunc(started, func(sender *ast.GoStmt) bool {
			return flow.points[sender].repeats() || !sendsOnce[sender]
		}) {
			fix = fmt.Sprintf("give %s a buffer of %d", channel.Name, len(started))
		}
		caseText := "default"
		if abandoning.Comm != nil {
			caseText = astutils.GoFmt(abandoning.Comm)
		}
		message := fmt.Sprintf(
			"goroutine can block forever sending on unbuffered channel %s once the select takes the %s case; "+
				"%s or select on cancellation in the sender",
			channel.Name, caseText, fix)
		for _, sender := range started {
			f.report(sender, message)
		}
	}
}

// sendsOnce reports whether the goroutine started by stmt sends on channel at most once on every path,
// counting the sends of the functions it calls.
func (f *goroutineLeakFinder) sendsOnce(stmt *ast.GoStmt, channel leakChannel) bool {
	spawned := goroutineLit(stmt, channel)
	if spawned.lit == nil {
		return f.calleeSendCount(stmt.Call, channel) == 1
	}
	return f.sendCount(spawned.lit.Body, spawned.channel) == 1
}

// sendCount returns how many times node can send on channel on a single path, capped at 2:
// the branches of an if, switch or select are alternatives, and a send in a loop or nested function literal
// can run more than once.
func (f *goroutineLeakFinder) sendCount(node ast.Node, channel leakChannel) int {
	if node == nil {
		return 0
	}
	sends := 0
	ast.Inspect(node, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit:
			if f.sendsOn(s, channel, true) {
				sends += 2
			}
			return false
		case *ast.BlockStmt:
			sends += f.listSendCount(s.List, channel)
			return false
		case *ast.CommClause:
			sends += f.sendCount(s.Comm, channel) + f.listSendCount(s.Body, channel)
			return false
		case *ast.IfStmt:
			sends += f.sendCount(s.Init, channel) + f.sendCount(s.Cond, channel) +
				max(f.sendCount(s.Body, channel), f.sendCount(s.Else, channel))
			return false
		case *ast.SwitchStmt:
			sends += f.sendCount(s.Init, channel) + f.sendCount(s.Tag, channel) + f.maxClauseSends(s.Body, channel)
			return false
		case *ast.TypeSwitchStmt:
			sends += f.sendCount(s.Init, channel) + f.sendCount(s.Assign, channel) + f.maxClauseSends(s.Body, channel)
			return false
		case *ast.SelectStmt:
			sends += f.maxClauseSends(s.Body, channel)
			return false
		case *ast.SendStmt:
			if isChannelIdent(s.Chan, channel) {
				sends++
			}
		case *ast.CallExpr:
			// A function literal called in place, deferred or started runs once each time the call does.
			if lit, ok := ast.Unparen(s.Fun).(*ast.FuncLit); ok {
				sends += f.sendCount(lit.Body, channel)
				for _, arg := range s.Args {
					sends += f.sendCount(arg, channel)
				}
				return false
			}
			sends += f.calleeSendCount(s, channel)
		}
		return true
	})
	return min(sends, 2)
}

// listSendCount returns the sendCount of the statements in list run in order. The body of an if that cannot
// fall through is an alternative to the statements after the if, not an addition to them.
func (f *goroutineLeakFinder) listSendCount(list []ast.Stmt, channel leakChannel) int {
	sends := 0
	for i, stmt := range list {
		ifStmt, ok := stmt.(*ast.IfStmt)
		if !ok || !f.leavesBlock(ifStmt.Body.List) {
			sends += f.sendCount(stmt, channel)
			continue
		}
		head := f.sendCount(ifStmt.Init, channel) + f.sendCount(ifStmt.Cond, channel)
		rest := f.sendCount(ifStmt.Else, channel) + f.listSendCount(list[i+1:], channel)
		return min(sends+head+max(f.sendCount(ifStmt.Body, channel), rest), 2)
	}
	return min(sends, 2)
}

// leavesBlock reports whether a block ending with list cannot run on into the statements after it:
// its last statement returns, panics or exits the process.
func (f *goroutineLeakFinder) leavesBlock(list []ast.Stmt) bool {
	if len(list) == 0 {
		return false
	}
	switch last := list[len(list)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.ExprStmt:
		call, ok := last.X.(*ast.CallExpr)
		return ok && !f.mayReturn(call)
	}
	return false
}

// maxClauseSends returns the largest sendCount of the clauses in body, one of which runs.
// A clause that ends in fallthrough also runs the body of the next clause.
func (f *goroutineLeakFinder) maxClauseSends(body *ast.BlockStmt, channel leakChannel) int {
	sends, next := 0, 0 // next: the sends of the following clause's body and the bodies it falls through to
	for _, clause := range slices.Backward(body.List) {
		caseClause, ok := clause.(*ast.CaseClause)
		if !ok {
			sends = max(sends, f.sendCount(clause, channel))
			continue
		}
		fallsThrough := 0
		if len(caseClause.Body) > 0 {
			if branch, ok := caseClause.Body[len(caseClause.Body)-1].(*ast.BranchStmt); ok && branch.Tok == token.FALLTHROUGH {
				fallsThrough = next
			}
		}
		// Count the body once: counting it again for sends would double the work at every nested switch.
		next = f.listSendCount(caseClause.Body, channel) + fallsThrough
		exprSends := 0
		for _, expr := range caseClause.List {
			exprSends += f.sendCount(expr, channel)
		}
		sends = max(sends, exprSends+next)
	}
	return min(sends, 2)
}

// calleeSendCount returns the sendCount of the function call calls with channel, or 0 if callSends cannot see it.
// A recursive call counts as one send: it sends as often as the function being counted, which sends at least once.
func (f *goroutineLeakFinder) calleeSendCount(call *ast.CallExpr, channel leakChannel) int {
	if slices.ContainsFunc(call.Args, func(arg ast.Expr) bool { return isChannelIdent(arg, channel) }) &&
		slices.Contains(f.callees, f.callee(call)) {
		return 1
	}
	sends := 0
	f.inCallee(call, channel, func(body *ast.BlockStmt, param leakChannel) {
		sends = f.sendCount(body, param)
	})
	return sends
}

// checkLoopSenders reports senders started in a loop when no select receives from the channel: they leak
// only if the channel is received once each time it is made, as more receives may match the loop's count.
func (f *goroutineLeakFinder) checkLoopSenders(flow *leakFlow, made leakMake, senders []*ast.GoStmt, receives []ast.Node) {
	if len(receives) != 1 {
		return
	}
	madeAt := flow.points[made.node]
	// main runs once: the senders it leaves blocked stay until the process exits, but pile up only
	// if it makes the channel again.
	if f.isMain && !madeAt.repeats() {
		return
	}
	// A loop around the make starts a new channel each pass: only a loop inside it repeats on one channel.
	repeats := func(p flowPoint) bool { return flowPoint{p.block, p.index + 1}.reaches(atPoint(p), atPoint(madeAt)) }
	loopSender := slices.IndexFunc(senders, func(sender *ast.GoStmt) bool { return repeats(flow.points[sender]) })
	if loopSender < 0 || repeats(flow.pointOf(receives[0])) {
		return
	}
	channel := made.channel
	f.report(senders[loopSender], fmt.Sprintf(
		"goroutines started in a loop send on unbuffered channel %s, but %s is received only once; "+
			"every sender but the one received from blocks forever",
		channel.Name, channel.Name))
}

func (f *goroutineLeakFinder) report(node *ast.GoStmt, message string) {
	if f.reported[node] {
		return
	}
	f.reported[node] = true
	f.failures = append(f.failures, lint.Failure{
		Confidence: 0.8,
		Failure:    message,
		Node:       node,
		Category:   lint.FailureCategoryLogic,
	})
}

// mayReturn reports whether call can return, for cfg.New: calls to panic and calls that exit the process cannot.
func (f *goroutineLeakFinder) mayReturn(call *ast.CallExpr) bool {
	return !isBuiltin(call.Fun, "panic") && !f.exits(call)
}

// exits reports whether call, which may be nil, exits the process without running deferred calls, such as [log.Fatal]
// or [os.Exit]. astutils.IsCallToExitFunction is broader: it also counts calls that may return, such as [flag.Parse],
// or panic, such as [log.Panic]. f.imports maps the file's import names to their paths, so aliased imports count too.
func (f *goroutineLeakFinder) exits(call *ast.CallExpr) bool {
	if call == nil {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	// A package name has no object: one that has is a local declaration shadowing the import.
	if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Obj == nil {
		if path, isImport := f.importPath(pkg); isImport {
			return exitSkippingDefers[path][sel.Sel.Name]
		}
	}
	// A method exits only if it is one of the log functions' namesakes on [log.Logger], which only types tell,
	// unless the receiver is declared with a type of package testing, whose Fatal methods end only the goroutine.
	if !exitSkippingDefers["log"][sel.Sel.Name] || f.declaredFromTesting(sel.X) {
		return false
	}
	selection, ok := f.typesInfo().Selections[sel]
	return ok && isNamedType(methodRecv(selection), "log", "Logger")
}

// importPath returns the path of the package name refers to, if it names an import. In the file being linted the
// syntax tells, through f.imports; in another file of the package, such as that of a callee, only types do,
// since its imports can differ.
func (f *goroutineLeakFinder) importPath(name *ast.Ident) (string, bool) {
	if file := f.file.AST; file.FileStart <= name.Pos() && name.Pos() < file.FileEnd {
		path, ok := f.imports[name.Name]
		return path, ok
	}
	pkg, ok := f.typesInfo().Uses[name].(*types.PkgName)
	if !ok {
		return "", false
	}
	return pkg.Imported().Path(), true
}

// declaredFromTesting reports whether expr names a parameter or variable declared with a type of package testing,
// or a pointer to one, as t in func TestX(t *[testing.T]).
func (f *goroutineLeakFinder) declaredFromTesting(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	if !ok || ident.Obj == nil {
		return false
	}
	var typ ast.Expr
	switch decl := ident.Obj.Decl.(type) {
	case *ast.Field:
		typ = decl.Type
	case *ast.ValueSpec:
		typ = decl.Type
	}
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	sel, ok := typ.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Obj == nil && f.imports[pkg.Name] == "testing"
}

// methodRecv returns the receiver type, without a pointer, of the method selection selects: for a method promoted
// from an embedded field, such as Wait on a struct embedding [sync.WaitGroup], the embedded type that declares it.
// It returns nil if selection selects a field.
func methodRecv(selection *types.Selection) types.Type {
	method, ok := selection.Obj().(*types.Func)
	if !ok {
		return nil
	}
	return pointee(method.Signature().Recv().Type())
}

// pointee returns the type t points to, or t if it is not a pointer, with aliases resolved.
func pointee(t types.Type) types.Type {
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	return types.Unalias(t)
}

// typesInfo returns the package's type information, type-checking the package on first use. The information may be
// partial: imports outside the standard library are not resolved.
func (f *goroutineLeakFinder) typesInfo() *types.Info {
	if f.info == nil {
		_ = f.file.Pkg.TypeCheck() // errors leave partial information, which is still used
		f.info = f.file.Pkg.TypesInfo()
	}
	return f.info
}

func (f *goroutineLeakFinder) spawnSends(stmt *ast.GoStmt, channel leakChannel) bool {
	return f.spawnSendsOn(stmt, channel, false)
}

// spawnSignals reports whether the goroutine started by stmt sends on channel, counting sends that are a case of
// a select with other cases: a receive from channel still shows that such a send happened.
func (f *goroutineLeakFinder) spawnSignals(stmt *ast.GoStmt, channel leakChannel) bool {
	return f.spawnSendsOn(stmt, channel, true)
}

func (f *goroutineLeakFinder) spawnSendsOn(stmt *ast.GoStmt, channel leakChannel, withGuarded bool) bool {
	spawned := goroutineLit(stmt, channel)
	if spawned.lit == nil {
		return f.callSends(stmt.Call, channel, withGuarded)
	}
	return f.sendsOn(spawned.lit.Body, spawned.channel, withGuarded)
}

// leakLit is the function literal a go statement starts, and the name its body uses for a channel.
type leakLit struct {
	lit     *ast.FuncLit // nil if the go statement does not start a function literal
	channel leakChannel
}

// goroutineLit returns the function literal stmt starts, or nil, and the name its body uses for channel:
// the parameter it is passed as, or channel itself.
func goroutineLit(stmt *ast.GoStmt, channel leakChannel) leakLit {
	lit, ok := stmt.Call.Fun.(*ast.FuncLit)
	if !ok {
		return leakLit{nil, channel}
	}
	for i, arg := range stmt.Call.Args {
		if isChannelIdent(arg, channel) {
			if param := paramAt(lit.Type, i); param != nil {
				return leakLit{lit, param}
			}
		}
	}
	return leakLit{lit, channel}
}

// signalEnds reports whether the goroutine started by stmt can no longer send on channel once it has sent on
// or closed other, so that a receive from other means it cannot block on channel. Sends on other it cannot see,
// such as those made in called functions, are assumed to end it.
func (f *goroutineLeakFinder) signalEnds(stmt *ast.GoStmt, channel, other leakChannel) bool {
	spawned := goroutineLit(stmt, channel)
	if spawned.lit == nil {
		return true
	}
	lit, litChannel, litOther := spawned.lit, spawned.channel, goroutineLit(stmt, other).channel
	flow := newLeakFlow(lit.Body, f.mayReturn)
	sendsOnChannel := func(p flowPoint) bool {
		return p.index < len(p.block.Nodes) && f.sendsOn(p.block.Nodes[p.index], litChannel, true)
	}
	for node := range flow.points {
		send, isSend := node.(*ast.SendStmt)
		signals := (isSend && isChannelIdent(send.Chan, litOther)) || isCloseOf(stmtCall(asStmt(node)), litOther)
		if signals && flow.after(node).reaches(sendsOnChannel, nil) {
			return false
		}
	}
	return true
}

// closesSomewhere reports whether the goroutine started by stmt closes channel in a statement of its own body,
// outside function literals: signalEnds sees only those.
func closesSomewhere(stmt *ast.GoStmt, channel leakChannel) bool {
	spawned := goroutineLit(stmt, channel)
	lit, channel := spawned.lit, spawned.channel
	if lit == nil {
		return false
	}
	found := false
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok || found {
			return false
		}
		if s, ok := n.(ast.Stmt); ok && isCloseOf(stmtCall(s), channel) {
			found = true
		}
		return true
	})
	return found
}

func isCloseOf(call *ast.CallExpr, channel leakChannel) bool {
	return call != nil && isBuiltin(call.Fun, "close") && len(call.Args) == 1 && isChannelIdent(call.Args[0], channel)
}

func asStmt(node ast.Node) ast.Stmt {
	s, _ := node.(ast.Stmt)
	return s
}

// closesOnExit reports whether the goroutine started by stmt closes channel in a defer among the top-level statements
// of its body, or as the last statement of its body, so that a receive from channel means the goroutine has finished.
func closesOnExit(stmt *ast.GoStmt, channel leakChannel) bool {
	spawned := goroutineLit(stmt, channel)
	lit, channel := spawned.lit, spawned.channel
	if lit == nil {
		return false
	}
	isClose := func(call *ast.CallExpr) bool { return isCloseOf(call, channel) }
	list := lit.Body.List
	if isClose(lastCall(list)) {
		return true
	}
	return slices.ContainsFunc(list, func(stmt ast.Stmt) bool {
		deferred, ok := stmt.(*ast.DeferStmt)
		if !ok {
			return false
		}
		if isClose(deferred.Call) {
			return true
		}
		// A deferred function literal whose body closes channel among its top-level statements.
		deferredLit, ok := deferred.Call.Fun.(*ast.FuncLit)
		return ok && slices.ContainsFunc(deferredLit.Body.List, func(stmt ast.Stmt) bool { return isClose(stmtCall(stmt)) })
	})
}

// signalsAfterWait reports whether the goroutine started by stmt waits, as in wg.Wait(), and then signals on channel:
// it closes channel on exit, or sends on it in a top-level statement after the wait, so that a receive from channel
// means the goroutines it waited for have finished.
func (f *goroutineLeakFinder) signalsAfterWait(stmt *ast.GoStmt, channel leakChannel) bool {
	spawned := goroutineLit(stmt, channel)
	if spawned.lit == nil {
		return false
	}
	list := spawned.lit.Body.List
	wait := slices.IndexFunc(list, func(stmt ast.Stmt) bool {
		call, ok := stmtExpr(stmt).(*ast.CallExpr)
		if !ok {
			return false
		}
		// The same spawn is asked about for each select and channel: check its Wait call once.
		waits, seen := f.waits[call]
		if !seen {
			waits = f.mayBeWaitGroupWait(call, 0)
			f.waits[call] = waits
		}
		return waits
	})
	if wait < 0 {
		return false
	}
	return closesOnExit(stmt, channel) || slices.ContainsFunc(list[wait+1:], func(stmt ast.Stmt) bool {
		send, ok := stmt.(*ast.SendStmt)
		return ok && isChannelIdent(send.Chan, spawned.channel)
	})
}

// mayBeWaitGroupWait reports whether call can wait as [sync.WaitGroup.Wait] does. At depth 0 call must be an X.Wait()
// call without arguments: that method, a Wait method whose receiver type is unresolved, a Wait() method of an interface
// or type parameter that a pointer to a [sync.WaitGroup] can satisfy, or a Wait method declared in the package
// that itself waits before it returns. Deeper, in the body of such a method, any function of the package it calls
// is followed too, at most goroutineLeakCalleeDepth deep.
func (f *goroutineLeakFinder) mayBeWaitGroupWait(call *ast.CallExpr, depth int) bool {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Wait" && len(call.Args) == 0 {
		selection, ok := f.typesInfo().Selections[sel]
		if !ok {
			return true
		}
		if selection.Kind() == types.FieldVal {
			// A field of type func(), as in o.Wait(), can hold the method value wg.Wait.
			return types.Identical(selection.Type().Underlying(), waitGroupMethods["Wait"])
		}
		recv := methodRecv(selection)
		if isNamedType(recv, "sync", "WaitGroup") {
			return true
		}
		if recv != nil && types.IsInterface(recv) {
			iface := dispatchedInterface(selection)
			return iface != nil && waitGroupCanSatisfy(iface)
		}
	} else if depth == 0 {
		return false
	}
	decl := f.callee(call)
	if decl == nil || decl.Body == nil || depth >= goroutineLeakCalleeDepth {
		return false
	}
	return f.waitsOnEveryReturn(decl.Body, depth)
}

// waitsOnEveryReturn reports whether every path through body that returns makes a call that can wait
// as [sync.WaitGroup.Wait] does, itself or in a deferred call: a wait under a condition, or after an early return,
// does not hold back every call. Paths that panic or exit the process do not return.
func (f *goroutineLeakFinder) waitsOnEveryReturn(body *ast.BlockStmt, depth int) bool {
	flow := newLeakFlow(body, f.mayReturn)
	if len(flow.blocks) == 0 {
		return false
	}
	returns := func(p flowPoint) bool {
		if !p.ends() {
			return false
		}
		if len(p.block.Nodes) > 0 {
			if stmt, ok := p.block.Nodes[len(p.block.Nodes)-1].(*ast.ExprStmt); ok {
				if call, ok := stmt.X.(*ast.CallExpr); ok && !f.mayReturn(call) {
					return false
				}
			}
		}
		return true
	}
	waits := func(p flowPoint) bool {
		return p.index < len(p.block.Nodes) && f.nodeWaits(p.block.Nodes[p.index], depth)
	}
	return !flowPoint{flow.blocks[0], 0}.reaches(returns, waits)
}

// nodeWaits reports whether node, a node of a control-flow graph, makes a call that can wait
// as [sync.WaitGroup.Wait] does before the function it is part of returns.
func (f *goroutineLeakFinder) nodeWaits(node ast.Node, depth int) bool {
	if deferred, ok := node.(*ast.DeferStmt); ok {
		// A deferred call runs before the function returns.
		if lit, ok := ast.Unparen(deferred.Call.Fun).(*ast.FuncLit); ok {
			return f.waitsOnEveryReturn(lit.Body, depth)
		}
		return f.mayBeWaitGroupWait(deferred.Call, depth+1)
	}
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if found {
			return false
		}
		switch n := n.(type) {
		case *ast.GoStmt:
			return false // a Wait in another goroutine does not hold the function back
		case *ast.FuncLit:
			return false // a Wait in a function literal need not run before the function returns
		case *ast.CallExpr:
			// A function literal called on the spot runs before the call returns.
			if lit, ok := ast.Unparen(n.Fun).(*ast.FuncLit); ok {
				found = f.waitsOnEveryReturn(lit.Body, depth) || slices.ContainsFunc(n.Args, func(arg ast.Expr) bool {
					return f.nodeWaits(arg, depth)
				})
				return false
			}
			found = f.mayBeWaitGroupWait(n, depth+1)
		}
		return !found
	})
	return found
}

// dispatchedInterface returns the interface, or the constraint of the type parameter, whose dynamic value
// the method selection selects is called on, following embedded struct fields; or nil if there is none.
func dispatchedInterface(selection *types.Selection) *types.Interface {
	t := selection.Recv()
	index := selection.Index()
	for _, i := range index[:len(index)-1] {
		fields, ok := pointee(t).Underlying().(*types.Struct)
		if !ok {
			return nil
		}
		t = fields.Field(i).Type()
	}
	iface, _ := pointee(t).Underlying().(*types.Interface)
	return iface
}

// waitGroupMethods are the signatures of the methods of a pointer to a [sync.WaitGroup], by name.
var waitGroupMethods = map[string]*types.Signature{
	"Add":  types.NewSignatureType(nil, nil, nil, types.NewTuple(types.NewParam(token.NoPos, nil, "", types.Typ[types.Int])), nil, false),
	"Done": types.NewSignatureType(nil, nil, nil, nil, nil, false),
	"Wait": types.NewSignatureType(nil, nil, nil, nil, nil, false),
	"Go": types.NewSignatureType(nil, nil, nil, types.NewTuple(types.NewParam(token.NoPos, nil, "",
		types.NewSignatureType(nil, nil, nil, nil, nil, false))), nil, false),
}

// waitGroupCanSatisfy reports whether a pointer to a [sync.WaitGroup] has every method of iface
// and is in its type set.
func waitGroupCanSatisfy(iface *types.Interface) bool {
	if !waitGroupInTypeSet(iface) {
		return false
	}
	for method := range iface.Methods() {
		want, ok := waitGroupMethods[method.Name()]
		if !ok || !types.Identical(method.Signature(), want) {
			return false
		}
	}
	return true
}

// waitGroupInTypeSet reports whether the type terms of iface, a constraint such as interface{ *pool; Wait() },
// allow a pointer to a [sync.WaitGroup]. An interface with methods only allows any type.
func waitGroupInTypeSet(iface *types.Interface) bool {
	if iface.IsMethodSet() {
		return true
	}
	var allows func(t types.Type) bool
	allows = func(t types.Type) bool {
		switch t := t.Underlying().(type) {
		case *types.Interface:
			return waitGroupInTypeSet(t)
		case *types.Union:
			for term := range t.Terms() {
				if allows(term.Type()) {
					return true
				}
			}
			return false
		case *types.Pointer:
			return isNamedType(types.Unalias(t.Elem()), "sync", "WaitGroup")
		default:
			return false
		}
	}
	for embedded := range iface.EmbeddedTypes() {
		if !allows(embedded) {
			return false
		}
	}
	return true
}

// sendsOn reports whether body sends on channel other than as a case of a select that has another case to take instead,
// or in any way if withGuarded is set.
func (f *goroutineLeakFinder) sendsOn(body ast.Node, channel leakChannel, withGuarded bool) bool {
	found := false
	guarded := map[ast.Node]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if found || guarded[n] {
			return false
		}
		switch s := n.(type) {
		case *ast.SelectStmt:
			if !withGuarded && len(s.Body.List) > 1 {
				for _, stmt := range s.Body.List {
					if clause, _ := stmt.(*ast.CommClause); clause.Comm != nil {
						guarded[clause.Comm] = true
					}
				}
			}
		case *ast.SendStmt:
			found = isChannelIdent(s.Chan, channel)
		case *ast.CallExpr:
			found = f.callSends(s, channel, withGuarded)
		}
		return true
	})
	return found
}

func (f *goroutineLeakFinder) callSends(call *ast.CallExpr, channel leakChannel, withGuarded bool) bool {
	found := false
	f.inCallee(call, channel, func(body *ast.BlockStmt, param leakChannel) {
		found = f.sendsOn(body, param, withGuarded)
	})
	return found
}

// inCallee calls inspect with the body of the function call calls and the parameter it passes channel as,
// if that function is declared in the package and not already being inspected deeper than goroutineLeakCalleeDepth.
func (f *goroutineLeakFinder) inCallee(call *ast.CallExpr, channel leakChannel, inspect func(body *ast.BlockStmt, param leakChannel)) {
	if len(f.callees) >= goroutineLeakCalleeDepth {
		return
	}
	argIndex := slices.IndexFunc(call.Args, func(arg ast.Expr) bool { return isChannelIdent(arg, channel) })
	if argIndex < 0 {
		return
	}
	callee := f.callee(call)
	if callee == nil || callee.Body == nil || slices.Contains(f.callees, callee) {
		return
	}
	param := paramAt(callee.Type, argIndex)
	if param == nil {
		return
	}
	// f.callees holds only the callees being inspected, so a callee is checked again for each parameter it is passed to.
	f.callees = append(f.callees, callee)
	defer func() { f.callees = f.callees[:len(f.callees)-1] }()
	inspect(callee.Body, param)
}

func (f *goroutineLeakFinder) callee(call *ast.CallExpr) *ast.FuncDecl {
	if f.decls == nil {
		f.decls = packageFuncDecls(f.file)
	}
	fun := call.Fun
	// Explicit type arguments, as in genericSend[int](c, v), wrap the function name.
	switch index := fun.(type) {
	case *ast.IndexExpr:
		fun = index.X
	case *ast.IndexListExpr:
		fun = index.X
	}
	switch fun := fun.(type) {
	case *ast.Ident:
		// The syntax is exact for a plain call: a local variable can shadow a package function of the same name.
		if fun.Obj != nil && fun.Obj.Kind != ast.Fun {
			return nil
		}
		return singleDecl(f.decls[fun.Name], "")
	case *ast.SelectorExpr:
		receiver, ok := fun.X.(*ast.Ident)
		if ok && receiver.Obj == nil && f.imports[receiver.Name] != "" {
			return nil // a function of another package
		}
		// A method: only types tell which one, as in w.s.send(c).
		info := f.typesInfo()
		switch obj := info.Uses[fun.Sel].(type) {
		case *types.Func:
			// Origin is the generic method an instance was made from. The importer has its own file set, so
			// the position of an imported method can equal that of a function here: the definition must match.
			origin := obj.Origin()
			if decl := f.declAt(origin.Pos()); decl != nil && info.Defs[decl.Name] == origin {
				return decl
			}
			return nil
		case nil:
			// Unresolved, as with types from imports outside the standard library: guess from the syntax.
		default:
			return nil // a field of function type
		}
		if !ok || receiver.Obj == nil {
			return nil
		}
		typeName := declaredTypeName(receiver.Obj)
		if typeName == "" {
			return nil
		}
		return singleDecl(f.decls[fun.Sel.Name], typeName)
	}
	return nil
}

// declAt returns the function in the package whose name is at pos, or nil.
func (f *goroutineLeakFinder) declAt(pos token.Pos) *ast.FuncDecl {
	if f.declsAt == nil {
		f.declsAt = map[token.Pos]*ast.FuncDecl{}
		for _, decls := range f.decls {
			for _, decl := range decls {
				f.declsAt[decl.Name.Pos()] = decl
			}
		}
	}
	return f.declsAt[pos]
}

// declaredTypeName returns the name of the type a parameter or variable was declared with, or initialized to
// as in s := &T{}, or "" if unknown.
//
//nolint:staticcheck // TODO: ast.Object is deprecated
func declaredTypeName(obj *ast.Object) string {
	isObj := func(expr ast.Expr) bool {
		ident, ok := expr.(*ast.Ident)
		return ok && ident.Obj == obj
	}
	switch decl := obj.Decl.(type) {
	case *ast.Field:
		return localTypeName(decl.Type)
	case *ast.ValueSpec:
		if decl.Type != nil {
			return localTypeName(decl.Type)
		}
		if i := slices.IndexFunc(decl.Names, func(name *ast.Ident) bool { return name.Obj == obj }); i >= 0 && len(decl.Values) == len(decl.Names) {
			return constructedTypeName(decl.Values[i])
		}
	case *ast.AssignStmt:
		if i := slices.IndexFunc(decl.Lhs, isObj); i >= 0 && len(decl.Rhs) == len(decl.Lhs) {
			return constructedTypeName(decl.Rhs[i])
		}
	}
	return ""
}

// constructedTypeName returns the name of the type in this package that expr builds with T{}, &T{} or new(T), or "".
func constructedTypeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		if lit, ok := e.X.(*ast.CompositeLit); ok && e.Op == token.AND {
			return localTypeName(lit.Type)
		}
	case *ast.CompositeLit:
		return localTypeName(e.Type)
	case *ast.CallExpr:
		if astutils.IsIdent(e.Fun, "new") && len(e.Args) == 1 {
			return localTypeName(e.Args[0])
		}
	}
	return ""
}

// localTypeName returns the name of a type defined in this package, dropping any pointer and type arguments,
// or "" if expr is not one.
func localTypeName(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.Ident:
			return e.Name
		case *ast.StarExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		default:
			return ""
		}
	}
}

// singleDecl returns the only function in decls with the given receiver type ("" for a plain function), or nil.
func singleDecl(decls []*ast.FuncDecl, receiverType string) *ast.FuncDecl {
	var match *ast.FuncDecl
	for _, decl := range decls {
		declReceiver := ""
		if decl.Recv != nil {
			declReceiver = typeparams.ReceiverType(decl)
		}
		if declReceiver != receiverType {
			continue
		}
		if match != nil {
			return nil
		}
		match = decl
	}
	return match
}

// packageFuncDecls returns the functions of file's package by name. A directory can also hold an external test package
// (package x_test), whose functions file cannot call: they are left out.
func packageFuncDecls(file *lint.File) map[string][]*ast.FuncDecl {
	decls := map[string][]*ast.FuncDecl{}
	for _, pkgFile := range file.Pkg.Files() {
		if pkgFile.AST.Name.Name != file.AST.Name.Name {
			continue
		}
		for _, decl := range pkgFile.AST.Decls {
			if funcDecl, ok := decl.(*ast.FuncDecl); ok {
				decls[funcDecl.Name.Name] = append(decls[funcDecl.Name.Name], funcDecl)
			}
		}
	}
	return decls
}

func paramAt(funcType *ast.FuncType, index int) leakChannel {
	position := 0
	for _, field := range funcType.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			return nil
		}
		names := max(len(field.Names), 1)
		if index < position+names {
			if len(field.Names) == 0 || field.Names[index-position].Name == "_" {
				return nil
			}
			return field.Names[index-position].Obj
		}
		position += names
	}
	return nil
}

// isUnbufferedMake reports whether call makes an unbuffered channel. The syntax settles a channel type and a size
// written out; type information settles named types and constant sizes when it resolves them.
func (f *goroutineLeakFinder) isUnbufferedMake(call *ast.CallExpr) bool {
	if len(call.Args) == 0 || len(call.Args) > 2 {
		return false
	}
	// The syntax is exact for types and sizes written out, as in most make calls.
	switch call.Args[0].(type) {
	case *ast.ArrayType, *ast.MapType:
		return false
	case *ast.ChanType:
		if len(call.Args) == 1 {
			return true
		}
		if size, ok := call.Args[1].(*ast.BasicLit); ok && size.Kind == token.INT {
			// Zero can be written in other ways, as 0x0 or 00.
			return constant.Sign(constant.MakeFromLiteral(size.Value, size.Kind, 0)) == 0
		}
	}
	// A size computed at run time, as in make(chan int, n), makes a channel taken as buffered.
	if len(call.Args) == 2 && !mayBeConstant(call.Args[1]) {
		return false
	}
	// A named type, as in make(IntChan), or a size that is not a literal, as in make(chan int, zero).
	info := f.typesInfo()
	made, ok := info.Types[call.Args[0]]
	if !ok || !made.IsType() {
		return false
	}
	if _, isChan := made.Type.Underlying().(*types.Chan); !isChan {
		return false
	}
	if len(call.Args) == 1 {
		return true
	}
	size := info.Types[call.Args[1]].Value
	return size != nil && constant.Sign(size) == 0
}

// mayBeConstant reports whether expr can be a constant expression: it calls nothing and names no local variable.
func mayBeConstant(expr ast.Expr) bool {
	return astutils.SeekNode[ast.Node](expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			return true
		case *ast.Ident:
			return n.Obj != nil && n.Obj.Kind != ast.Con
		}
		return false
	}) == nil
}

// channelUses returns the receives from made's channel in body outside select cases, as receive expressions
// or range statements, and whether the channel escapes: body uses it other than in them, its make and senders.
func channelUses(body *ast.BlockStmt, made leakMake, senders []*ast.GoStmt) ([]ast.Node, bool) {
	channel := made.channel
	var receives []ast.Node
	escapes := false
	skip := map[ast.Node]bool{made.node: true}
	for _, sender := range senders {
		skip[sender] = true
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if skip[n] {
			return false
		}
		switch s := n.(type) {
		case *ast.FuncLit:
			// A closure that uses the channel, such as a deferred drain, can run at any time: treat it as an escape.
			if astutils.SeekNode[*ast.Ident](s, func(n ast.Node) bool {
				ident, ok := n.(*ast.Ident)
				return ok && ident.Obj == channel
			}) != nil {
				escapes = true
			}
			return false
		case *ast.RangeStmt:
			if isChannelIdent(s.X, channel) {
				receives = append(receives, s)
				skip[s.X] = true
			}
		case *ast.CommClause:
			// Receives that are select cases are judged with their select, not counted here.
			if receive := channelReceive(s, channel); receive != nil {
				skip[receive] = true
			}
		case *ast.UnaryExpr:
			if isReceiveFrom(s, channel) {
				receives = append(receives, s)
				return false
			}
		case *ast.Ident:
			if s.Obj == channel {
				escapes = true
			}
		}
		return true
	})
	return receives, escapes
}

// abandoningClauses returns the clauses of sel that can stop the function receiving from made's channel:
// they do not receive from it, drain it or wait for a signal from the senders, and they can end the function
// without exiting the process (returning from main exits it), or make a new channel, before sel runs again.
func (f *goroutineLeakFinder) abandoningClauses(flow *leakFlow, sel *ast.SelectStmt, made leakMake, signaledBySenders func(leakChannel) bool) []*ast.CommClause {
	channel := made.channel
	selAt, madeAt := flow.selectPoint(sel), flow.points[made.node]
	// A path that exits the process leaves no goroutine behind.
	leaves := func(p flowPoint) bool {
		return p == madeAt || (!f.isMain && p.ends() && !f.exits(lastCall(p.block.Nodes)))
	}
	var abandoning []*ast.CommClause
	for _, stmt := range sel.Body.List {
		clause, _ := stmt.(*ast.CommClause)
		// A loop around sel that keeps the channel is assumed to run sel again, unless clause sets a variable
		// its condition reads: whether the condition ends it is otherwise unknown.
		returns := func(p flowPoint) bool {
			switch p.block.Kind {
			case cfg.KindForLoop, cfg.KindForPost, cfg.KindRangeLoop:
				return p.index == 0 && nodeContains(p.block.Stmt, sel) && !nodeContains(p.block.Stmt, made.node) &&
					!setsLoopCondition(clause, p.block.Stmt)
			}
			return p == selAt
		}
		if channelReceive(clause, channel) != nil || drains(clause, channel) {
			continue
		}
		if receive := clauseReceive(clause); receive != nil {
			if other, ok := ast.Unparen(receive.X).(*ast.Ident); ok && other.Obj != nil && signaledBySenders(other.Obj) {
				continue
			}
		}
		if flow.clauseStart(sel, clause).reaches(leaves, returns) {
			abandoning = append(abandoning, clause)
		}
	}
	return abandoning
}

// setsLoopCondition reports whether the body of clause assigns a variable the condition of loop reads.
func setsLoopCondition(clause *ast.CommClause, loop ast.Stmt) bool {
	forStmt, ok := loop.(*ast.ForStmt)
	if !ok || forStmt.Cond == nil {
		return false
	}
	var read []fieldAccess
	ast.Inspect(forStmt.Cond, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			// A method call, as in s.running(), may read every field of its receiver.
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
				if access := fieldPath(sel.X); access.root != nil {
					read = append(read, access)
				}
			}
			return true
		}
		if expr, ok := n.(ast.Expr); ok {
			if access := fieldPath(expr); access.root != nil {
				read = append(read, access)
				// Reading s.a reads only that field of s, not all of it; the index of a[i] is read too.
				_, isIndex := n.(*ast.IndexExpr)
				return isIndex
			}
		}
		return true
	})
	// Setting s.a also changes the s.a.b the condition may read, and a condition reading s.a reads the s.a.b set.
	isRead := func(expr ast.Expr) bool {
		access := fieldPath(expr)
		root, path := access.root, access.path
		return root != nil && slices.ContainsFunc(read, func(r fieldAccess) bool {
			return r.root == root &&
				(r.path == path || strings.HasPrefix(r.path, path+".") || strings.HasPrefix(path, r.path+"."))
		})
	}
	return slices.ContainsFunc(clause.Body, func(stmt ast.Stmt) bool {
		return astutils.SeekNode[ast.Node](stmt, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				return slices.ContainsFunc(s.Lhs, isRead)
			case *ast.IncDecStmt:
				return isRead(s.X)
			case *ast.UnaryExpr:
				// Taking the address, as in inc(&tries), lets the callee set it.
				return s.Op == token.AND && isRead(s.X)
			}
			return false
		}) != nil
	})
}

// fieldAccess is a variable and the fields selected from it.
type fieldAccess struct {
	root leakChannel
	path string // the fields selected from root, as ".a.b"
}

// fieldPath returns the object of the variable expr names or selects fields from, such as s in s.a.b,
// and the selected fields as ".a.b", or a nil root if expr is not such an expression. Dereferences and index
// expressions count as fields named "*" and "[]", so *p is p with path ".*" and a[i].b is a with path ".[].b".
func fieldPath(expr ast.Expr) fieldAccess {
	path := ""
	for {
		switch e := ast.Unparen(expr).(type) {
		case *ast.Ident:
			if e.Obj == nil {
				return fieldAccess{}
			}
			return fieldAccess{e.Obj, path}
		case *ast.SelectorExpr:
			path = "." + e.Sel.Name + path
			expr = e.X
		case *ast.StarExpr:
			path = ".*" + path
			expr = e.X
		case *ast.IndexExpr:
			path = ".[]" + path
			expr = e.X
		default:
			return fieldAccess{}
		}
	}
}

func clauseReceive(clause *ast.CommClause) *ast.UnaryExpr {
	if unary, ok := stmtExpr(clause.Comm).(*ast.UnaryExpr); ok && unary.Op == token.ARROW {
		return unary
	}
	return nil
}

// stmtExpr returns the expression an ExprStmt evaluates, or the single right-hand side of an AssignStmt, or nil.
func stmtExpr(stmt ast.Stmt) ast.Expr {
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		return s.X
	case *ast.AssignStmt:
		if len(s.Rhs) == 1 {
			return s.Rhs[0]
		}
	}
	return nil
}

func drains(clause *ast.CommClause, channel leakChannel) bool {
	isDrain := func(n ast.Node) bool {
		if s, ok := n.(*ast.RangeStmt); ok {
			return isChannelIdent(s.X, channel)
		}
		return isReceiveFrom(n, channel)
	}
	return slices.ContainsFunc(clause.Body, func(stmt ast.Stmt) bool {
		return astutils.SeekNode[ast.Node](stmt, isDrain) != nil
	})
}

// channelReceive returns the receive from channel that is clause's case, or nil.
func channelReceive(clause *ast.CommClause, channel leakChannel) *ast.UnaryExpr {
	if receive := clauseReceive(clause); receive != nil && isChannelIdent(receive.X, channel) {
		return receive
	}
	return nil
}

// receivesFrom reports whether a case of sel receives from channel.
func receivesFrom(sel *ast.SelectStmt, channel leakChannel) bool {
	return slices.ContainsFunc(sel.Body.List, func(stmt ast.Stmt) bool {
		clause, _ := stmt.(*ast.CommClause)
		return channelReceive(clause, channel) != nil
	})
}

// lastCall returns the call that is the last of nodes, if it is an expression statement, or nil.
func lastCall[N ast.Node](nodes []N) *ast.CallExpr {
	if len(nodes) == 0 {
		return nil
	}
	return stmtCall(asStmt(nodes[len(nodes)-1]))
}

// stmtCall returns the call stmt evaluates, if it is an expression statement, or nil.
func stmtCall(stmt ast.Stmt) *ast.CallExpr {
	s, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return nil
	}
	call, _ := s.X.(*ast.CallExpr)
	return call
}

func isReceiveFrom(node ast.Node, channel leakChannel) bool {
	unary, ok := node.(*ast.UnaryExpr)
	return ok && unary.Op == token.ARROW && isChannelIdent(unary.X, channel)
}

// isBuiltin reports whether expr names the builtin function name: a local declaration of that name has an object.
func isBuiltin(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name && ident.Obj == nil
}

func isChannelIdent(expr ast.Expr, channel leakChannel) bool {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && ident.Obj == channel
}

// isNode reports whether n is a T, for use as an astutils.SeekNode predicate.
func isNode[T ast.Node](n ast.Node) bool {
	_, ok := n.(T)
	return ok
}

// nodeContains reports whether inner lies within outer.
func nodeContains(outer, inner ast.Node) bool {
	return outer.Pos() <= inner.Pos() && inner.End() <= outer.End()
}

// leakFlow is the control-flow graph of a function body, with the points where its parts run.
type leakFlow struct {
	blocks []*cfg.Block
	points map[ast.Node]flowPoint // where each graph node runs, and the loop head of each range statement
	// bodies holds where the body of each select case starts, by its case statement, and where the case after
	// each clause is tried, by the clause: the default case runs there after the last other case.
	bodies map[ast.Node]flowPoint
}

// flowPoint is a point in a leakFlow: before the index-th node of block, or at its end.
type flowPoint struct {
	block *cfg.Block
	index int
}

func newLeakFlow(body *ast.BlockStmt, mayReturn func(*ast.CallExpr) bool) *leakFlow {
	flow := &leakFlow{blocks: cfg.New(body, mayReturn).Blocks, points: map[ast.Node]flowPoint{}, bodies: map[ast.Node]flowPoint{}}
	for _, block := range flow.blocks {
		for i, node := range block.Nodes {
			flow.points[node] = flowPoint{block, i}
		}
		start := flowPoint{block, 0}
		switch block.Kind {
		case cfg.KindRangeLoop:
			flow.points[block.Stmt] = start
		case cfg.KindSelectCaseBody:
			if clause, ok := block.Stmt.(*ast.CommClause); ok {
				flow.bodies[clause.Comm] = start
			}
		case cfg.KindSelectAfterCase:
			flow.bodies[block.Stmt] = start
		}
	}
	return flow
}

// reaches reports whether a path from p reaches a point target reports true for, without going past a point
// avoid reports true for. A point is reached again only through a loop.
func (p flowPoint) reaches(target, avoid func(flowPoint) bool) bool {
	if p.block == nil {
		return false
	}
	seen := map[*cfg.Block]bool{}
	stack := []flowPoint{p}
	for len(stack) > 0 {
		at := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for ; at.index <= len(at.block.Nodes); at.index++ {
			if target(at) {
				return true
			}
			if avoid != nil && avoid(at) {
				break
			}
		}
		if at.index <= len(at.block.Nodes) {
			continue // stopped at an avoided point
		}
		for _, succ := range at.block.Succs {
			if !seen[succ] {
				seen[succ] = true
				stack = append(stack, flowPoint{succ, 0})
			}
		}
	}
	return false
}

// repeats reports whether the function can run p again after it.
func (p flowPoint) repeats() bool {
	return flowPoint{p.block, p.index + 1}.reaches(atPoint(p), nil)
}

// ends reports whether p ends the function: it is the end of a block that returns, panics or exits the process.
// cfg leaves the block after the last case of a select without default empty and without successors,
// though the select waits there for a case instead of ending the function.
func (p flowPoint) ends() bool {
	return p.index == len(p.block.Nodes) && len(p.block.Succs) == 0 &&
		(p.block.Kind != cfg.KindSelectAfterCase || len(p.block.Nodes) > 0)
}

// after returns the point the function goes to once node has run: for the case statement of a select, the case body.
func (flow *leakFlow) after(node ast.Node) flowPoint {
	if body, ok := flow.bodies[node]; ok {
		return body
	}
	p := flow.points[node]
	p.index++
	return p
}

// pointOf returns the point of node: its own, or that of the graph node it is part of.
func (flow *leakFlow) pointOf(node ast.Node) flowPoint {
	if p, ok := flow.points[node]; ok {
		return p
	}
	for _, block := range flow.blocks {
		if i := slices.IndexFunc(block.Nodes, func(n ast.Node) bool { return nodeContains(n, node) }); i >= 0 {
			return flowPoint{block, i}
		}
	}
	return flowPoint{}
}

// selectPoint returns the point where sel starts: the graph runs the statements of its cases first, in order.
func (flow *leakFlow) selectPoint(sel *ast.SelectStmt) flowPoint {
	for _, stmt := range sel.Body.List {
		if clause, _ := stmt.(*ast.CommClause); clause.Comm != nil {
			return flow.points[clause.Comm]
		}
	}
	return flowPoint{}
}

// clauseStart returns the point where clause of sel starts to run.
func (flow *leakFlow) clauseStart(sel *ast.SelectStmt, clause *ast.CommClause) flowPoint {
	if clause.Comm != nil {
		return flow.bodies[clause.Comm]
	}
	for _, stmt := range slices.Backward(sel.Body.List) {
		if other, _ := stmt.(*ast.CommClause); other.Comm != nil {
			return flow.bodies[other]
		}
	}
	return flowPoint{}
}

func atPoint(p flowPoint) func(flowPoint) bool {
	return func(q flowPoint) bool { return q == p }
}
