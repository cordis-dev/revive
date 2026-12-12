package rule

import (
	"bytes"
	"go/ast"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/mgechev/revive/internal/astutils"
	"github.com/mgechev/revive/lint"
)

// UseAnyRule proposes to replace `interface{}` with its alias `any`.
type UseAnyRule struct {
	// goFiles has a func() []goFile by directory, so that files linted one by one do not read their siblings each time.
	goFiles sync.Map
}

var _ lint.ConfigurableRule = (*UseAnyRule)(nil)

// Configure forgets the files read before, since they may have changed. The rule has no arguments.
//
// Configuration implements the [lint.ConfigurableRule] interface.
func (r *UseAnyRule) Configure(_ lint.Arguments) error {
	r.goFiles.Clear()
	return nil
}

// Apply applies the rule to given file.
func (r *UseAnyRule) Apply(file *lint.File, _ lint.Arguments) []lint.Failure {
	if !file.Pkg.IsAtLeastGoVersion(lint.Go118) {
		return nil // nothing to do, the alias any was added in version 1.18
	}

	var failures []lint.Failure

	walker := lintUseAny{
		onFailure: func(failure lint.Failure) {
			failures = append(failures, failure)
		},
	}
	fileAst := file.AST
	ast.Walk(walker, fileAst)

	if len(failures) > 0 && !r.declaresAny(file) {
		for i, failure := range failures {
			failures[i].Fix = file.NewFix(failure.Node.Pos(), failure.Node.End(), "any")
		}
	}

	return failures
}

// Name returns the rule name.
func (*UseAnyRule) Name() string {
	return "use-any"
}

type lintUseAny struct {
	onFailure func(lint.Failure)
}

func (w lintUseAny) Visit(n ast.Node) ast.Visitor {
	it, ok := n.(*ast.InterfaceType)
	if !ok {
		return w
	}

	if len(it.Methods.List) != 0 {
		return w // it is not and empty interface
	}

	w.onFailure(lint.Failure{
		Node:       n,
		Confidence: 1,
		Category:   lint.FailureCategoryNaming,
		Failure:    "since Go 1.18 'interface{}' can be replaced by 'any'",
	})

	return w
}

// declaresAny reports whether the name any may mean something else than the predeclared type in the file:
// the file imports a package as any or declares it somewhere, or another file of the package declares it
// at the top level, even one that is not linted.
func (r *UseAnyRule) declaresAny(file *lint.File) bool {
	if _, ok := astutils.ImportPathsByName(file.AST)["any"]; ok {
		return true
	}
	for _, f := range file.Pkg.Files() {
		if f.AST.Scope.Lookup("any") != nil {
			return true
		}
	}
	isDeclaration := func(n ast.Node) bool {
		ident, ok := n.(*ast.Ident)
		return ok && ident.Name == "any" && ident.Obj != nil
	}
	return astutils.SeekNode[*ast.Ident](file.AST, isDeclaration) != nil || r.unlintedFileDeclaresAny(file)
}

// anyDeclarations are the ways gofmt writes a declaration of any at the top level. The last three are in parentheses,
// and any is alone on its line if it is a constant that repeats the expression before it, such as iota.
var anyDeclarations = [][]byte{
	[]byte("\nfunc any("), []byte("\nfunc any["), []byte("\ntype any "), []byte("\nvar any "), []byte("\nconst any "),
	[]byte("\n\tany "), []byte("\n\tany\n"), []byte("\n\tany\r\n"),
}

// unlintedFileDeclaresAny reports whether a file next to the given one that is not linted with it seems to declare any.
// There are such files if revive is given single files instead of a directory. It only searches their text,
// since parsing the whole directory for each file would be slow.
func (r *UseAnyRule) unlintedFileDeclaresAny(file *lint.File) bool {
	linted := map[string]bool{}
	for name := range file.Pkg.Files() {
		linted[filepath.Base(name)] = true
	}
	return slices.ContainsFunc(r.goFilesNextTo(file), func(f goFile) bool {
		return !linted[f.name] && f.seemsToDeclareAny()
	})
}

func (r *UseAnyRule) goFilesNextTo(file *lint.File) []goFile {
	dir := filepath.Dir(file.Name)
	cached, _ := r.goFiles.LoadOrStore(dir, sync.OnceValue(func() []goFile { return goFilesIn(dir) }))
	files, _ := cached.(func() []goFile)
	return files()
}

// goFile is a Go file of a directory. It is read when seemsToDeclareAny is first called.
type goFile struct {
	name              string
	seemsToDeclareAny func() bool
}

// goFilesIn returns the Go files in the directory, none if it is not on disk.
func goFilesIn(dir string) []goFile {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var files []goFile
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".go" {
			continue
		}
		files = append(files, goFile{name: entry.Name(), seemsToDeclareAny: sync.OnceValue(func() bool {
			content, err := os.ReadFile(filepath.Join(dir, entry.Name())) //nolint:gosec // G304: a file of the linted package
			return err == nil && slices.ContainsFunc(anyDeclarations, func(decl []byte) bool { return bytes.Contains(content, decl) })
		})})
	}
	return files
}
