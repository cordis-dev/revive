package rule

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"github.com/mgechev/revive/internal/astutils"
	"github.com/mgechev/revive/lint"
)

// UnnecessaryFormatRule spots calls to formatting functions without leveraging formatting directives.
type UnnecessaryFormatRule struct{}

// Apply applies the rule to given file.
func (*UnnecessaryFormatRule) Apply(file *lint.File, _ lint.Arguments) []lint.Failure {
	var failures []lint.Failure

	fileAst := file.AST
	walker := &lintUnnecessaryFormat{
		file: file,
		onFailure: func(failure lint.Failure) {
			failures = append(failures, failure)
		},
	}

	ast.Walk(walker, fileAst)

	return failures
}

// Name returns the rule name.
func (*UnnecessaryFormatRule) Name() string {
	return "unnecessary-format"
}

type lintUnnecessaryFormat struct {
	file      *lint.File
	onFailure func(lint.Failure)
}

type formattingSpec struct {
	formatArgPosition byte
	alternative       string
	// fixable tells that the function does the same without the final f, given only a format with no directives.
	// The others have no such twin in their package, or may be methods of a type that lacks it.
	fixable bool
}

var formattingFuncs = map[string]formattingSpec{
	"fmt.Appendf": {1, `"fmt.Append"`, true},
	"fmt.Errorf":  {0, `"errors.New"`, false},
	"fmt.Fprintf": {1, `"fmt.Fprint"`, true},
	"fmt.Fscanf":  {1, `"fmt.Fscan" or "fmt.Fscanln"`, false},
	"fmt.Printf":  {0, `"fmt.Print" or "fmt.Println"`, true},
	"fmt.Scanf":   {0, `"fmt.Scan"`, false},
	"fmt.Sprintf": {0, `"fmt.Sprint" or just the string itself"`, true},
	"fmt.Sscanf":  {1, `"fmt.Sscan"`, false},
	// standard logging functions
	"log.Fatalf": {0, `"log.Fatal"`, true},
	"log.Panicf": {0, `"log.Panic"`, true},
	"log.Printf": {0, `"log.Print"`, true},
	// Variable logger possibly being the std logger
	// Will trigger a false positive if all the following holds:
	//   1. the variable is not the std logger
	//   2. the Fatalf/Panicf/Printf method expects a string as first argument
	//      but the string is not expected to be a format string
	//   3. the actual first argument is a string literal
	//   4. the actual first argument does not contain a %
	"logger.Fatalf": {0, `"logger.Fatal"`, false},
	"logger.Panicf": {0, `"logger.Panic"`, false},
	"logger.Printf": {0, `"logger.Print"`, false},
	// standard testing functions
	// Variable t possibly being a testing.T
	// False positive risk: see comment on logger
	"t.Errorf": {0, `"t.Error"`, false},
	"t.Fatalf": {0, `"t.Fatal"`, false},
	"t.Logf":   {0, `"t.Log"`, false},
	"t.Skipf":  {0, `"t.Skip"`, false},
	// Variable b possibly being a testing.B
	// False positive risk: see comment on logger
	"b.Errorf": {0, `"b.Error"`, false},
	"b.Fatalf": {0, `"b.Fatal"`, false},
	"b.Logf":   {0, `"b.Log"`, false},
	"b.Skipf":  {0, `"b.Skip"`, false},
	// Variable f possibly being a testing.F
	// False positive risk: see comment on logger
	"f.Errorf": {0, `"f.Error"`, false},
	"f.Fatalf": {0, `"f.Fatal"`, false},
	"f.Logf":   {0, `"f.Log"`, false},
	"f.Skipf":  {0, `"f.Skip"`, false},
	// standard trace functions
	"trace.Logf": {2, `"trace.Log"`, false},
}

// fix returns the fix that drops the final f of the function, or nil if the function is not from the standard library.
func (w *lintUnnecessaryFormat) fix(fun ast.Expr, funcName string) *lint.Fix {
	pkg, _, _ := strings.Cut(funcName, ".")
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok || !astutils.IsImportedPkg(w.file.AST, sel.X, pkg) {
		return nil
	}
	return w.file.NewFix(sel.End()-1, sel.End(), "")
}

func (w *lintUnnecessaryFormat) Visit(n ast.Node) ast.Visitor {
	ce, ok := n.(*ast.CallExpr)
	if !ok || len(ce.Args) < 1 {
		return w
	}

	funcName := astutils.GoFmt(ce.Fun)
	spec, ok := formattingFuncs[funcName]
	if !ok {
		return w
	}

	pos := int(spec.formatArgPosition)
	if len(ce.Args) <= pos {
		return w // not enough params /!\
	}

	lit, ok := ce.Args[pos].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return w
	}

	// Inspect the string value, not its source spelling, to spot directives written as escapes, e.g. "\x25d".
	format, err := strconv.Unquote(lit.Value)
	if err != nil || strings.Contains(format, "%") {
		return w
	}

	failure := lint.Failure{
		Category:   lint.FailureCategoryOptimization,
		Node:       ce.Fun,
		Confidence: 0.8,
		Failure:    fmt.Sprintf("unnecessary use of formatting function %q, you can replace it with %s", funcName, spec.alternative),
	}
	if len(ce.Args) == pos+1 && spec.fixable {
		failure.Fix = w.fix(ce.Fun, funcName)
	}

	w.onFailure(failure)

	return w
}
