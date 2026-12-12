package lint

import (
	"errors"
	"go/ast"
	"go/token"
	"go/types"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	goversion "github.com/hashicorp/go-version"
	"golang.org/x/sync/errgroup"

	"github.com/mgechev/revive/internal/astutils"
	"github.com/mgechev/revive/internal/timing"
	"github.com/mgechev/revive/internal/typeparams"
)

// Package represents a package in the project.
type Package struct {
	fset *token.FileSet

	mu        sync.RWMutex
	files     map[string]*File
	goVersion *goversion.Version
	typesPkg  *types.Package            // the package, not its external test package
	typesPkgs map[string]*types.Package // every package in the directory, by name
	typesInfo *types.Info               // of all the packages in the directory
	// sortable is the set of types in the package that implement sort.Interface.
	sortable map[string]bool
	// main is whether this is a "main" package.
	main int

	logger *slog.Logger
	// imports, if not nil, finds the export data of the imports of this package and the others linted with it.
	imports *importBatch
	// prefetched makes the import prefetch, and its timing record, run once per package: every typed rule
	// calls TypeCheck on every file.
	prefetched sync.Once
}

var (
	trueValue  = 1
	falseValue = 2

	// Go111 is a constant representing the Go version 1.11.
	Go111 = goversion.Must(goversion.NewVersion("1.11"))
	// Go115 is a constant representing the Go version 1.15.
	Go115 = goversion.Must(goversion.NewVersion("1.15"))
	// Go117 is a constant representing the Go version 1.17.
	Go117 = goversion.Must(goversion.NewVersion("1.17"))
	// Go118 is a constant representing the Go version 1.18.
	Go118 = goversion.Must(goversion.NewVersion("1.18"))
	// Go121 is a constant representing the Go version 1.21.
	Go121 = goversion.Must(goversion.NewVersion("1.21"))
	// Go122 is a constant representing the Go version 1.22.
	Go122 = goversion.Must(goversion.NewVersion("1.22"))
	// Go124 is a constant representing the Go version 1.24.
	Go124 = goversion.Must(goversion.NewVersion("1.24"))
	// Go125 is a constant representing the Go version 1.25.
	Go125 = goversion.Must(goversion.NewVersion("1.25"))
	// Go126 is a constant representing the Go version 1.26.
	Go126 = goversion.Must(goversion.NewVersion("1.26"))
)

// Files return package's files.
func (p *Package) Files() map[string]*File {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.files
}

// IsMain returns if that's the main package.
func (p *Package) IsMain() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	switch p.main {
	case trueValue:
		return true
	case falseValue:
		return false
	}
	for _, f := range p.files {
		if f.isMain() {
			p.main = trueValue
			return true
		}
	}
	p.main = falseValue
	return false
}

// TypesPkg yields information on this package.
func (p *Package) TypesPkg() *types.Package {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.typesPkg
}

// TypesInfo yields type information of this package identifiers.
func (p *Package) TypesInfo() *types.Info {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.typesInfo
}

// Sortable yields a map of sortable types in this package.
func (p *Package) Sortable() map[string]bool {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.sortable
}

// TypeCheck performs type checking for given package.
func (p *Package) TypeCheck() error {
	// Deferred before the unlock to log once p.mu is released: rules waiting for it must not also wait for the log output.
	var logTiming func()
	defer func() {
		if logTiming != nil {
			logTiming()
		}
	}()

	if p.imports != nil {
		// Before locking p.mu: the prefetch waits until every package of the run is parsed, and rules
		// on the other files of this package must not wait with it.
		// Callers arriving while it runs wait in Do until it is done.
		p.prefetched.Do(func() {
			donePrefetch := timing.Track(p.logger, "import-prefetch")
			p.imports.prefetch(sharedImporter())
			donePrefetch()
		})
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	alreadyTypeChecked := p.typesInfo != nil || p.typesPkg != nil
	if alreadyTypeChecked {
		return nil
	}

	done := timing.Track(p.logger, "type-check")

	// A directory can hold a package and its external test package, as x and x_test. The type checker ignores
	// the files whose package name differs from the first file's, so each package is checked on its own,
	// at the same time, with its files in name order.
	groups := map[string][]*ast.File{}
	for _, filename := range slices.Sorted(maps.Keys(p.files)) {
		file := p.files[filename].AST
		groups[file.Name.Name] = append(groups[file.Name.Name], file)
	}
	names := slices.Sorted(maps.Keys(groups))
	if len(names) == 0 {
		return errors.New("no ast.File found")
	}
	// The package is the one most files declare, not counting x_test: a directory can also hold a generator
	// in package main, excluded from builds by a build constraint, so on a tie it is not main.
	mainName := names[0]
	for _, name := range names {
		if strings.HasSuffix(name, "_test") {
			continue
		}
		if strings.HasSuffix(mainName, "_test") || len(groups[name]) > len(groups[mainName]) ||
			len(groups[name]) == len(groups[mainName]) && mainName == "main" {
			mainName = name
		}
	}

	checked := make([]checkedPackage, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() { checked[i] = p.checkFiles(name, groups[name]) })
	}
	wg.Wait()

	// Remember the typechecking info, even if a check failed, since we will get partial information.
	// The packages' files are distinct, so one Info holds what all the checks found.
	p.typesPkgs = map[string]*types.Package{}
	errs := make([]error, len(checked))
	for i, c := range checked {
		p.typesPkgs[names[i]] = c.pkg
		errs[i] = c.err
		if p.typesInfo == nil {
			p.typesInfo = c.info
			continue
		}
		maps.Copy(p.typesInfo.Types, c.info.Types)
		maps.Copy(p.typesInfo.Defs, c.info.Defs)
		maps.Copy(p.typesInfo.Uses, c.info.Uses)
		maps.Copy(p.typesInfo.Scopes, c.info.Scopes)
		maps.Copy(p.typesInfo.Selections, c.info.Selections)
	}
	p.typesPkg = p.typesPkgs[mainName]
	err := errors.Join(errs...)
	if timing.Enabled(p.logger) {
		logTiming = func() {
			done("package", mainName, "packages", len(names), "files", len(p.files), "error", err)
		}
	}

	return err
}

// checkedPackage is what type-checking one package found.
type checkedPackage struct {
	pkg  *types.Package
	info *types.Info
	err  error
}

// checkFiles type-checks the files of the package name.
func (p *Package) checkFiles(name string, files []*ast.File) checkedPackage {
	config := &types.Config{
		// By setting a no-op error reporter, the type checker does as much work as possible.
		Error:    func(error) {},
		Importer: sharedImporter(),
	}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Scopes:     map[ast.Node]*types.Scope{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	pkg, err := config.Check(name, p.fset, files, info)
	return checkedPackage{pkg: pkg, info: info, err: err}
}

// typesPkgOf returns the type-checked package name in this directory, such as x or its external test package x_test.
func (p *Package) typesPkgOf(name string) *types.Package {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.typesPkgs[name]
}

// TypeOf returns the type of expression.
func (p *Package) TypeOf(expr ast.Expr) types.Type {
	p.mu.RLock()
	defer p.mu.RUnlock()

	if p.typesInfo == nil {
		return nil
	}

	return p.typesInfo.TypeOf(expr)
}

type sortableMethodsFlags int

// flags for sortable interface methods.
const (
	bfLen sortableMethodsFlags = 1 << iota
	bfLess
	bfSwap
)

// scanSortable collects the sortable types of the package and returns their number.
func (p *Package) scanSortable() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	sortableFlags := map[string]sortableMethodsFlags{}
	for _, f := range p.files {
		for _, decl := range f.AST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			isAMethodDeclaration := ok && fn.Recv != nil && len(fn.Recv.List) != 0
			if !isAMethodDeclaration {
				continue
			}

			recvType := typeparams.ReceiverType(fn)
			sortableFlags[recvType] |= getSortableMethodFlagForFunction(fn)
		}
	}

	p.sortable = make(map[string]bool, len(sortableFlags))
	for typ, ms := range sortableFlags {
		if ms == bfLen|bfLess|bfSwap {
			p.sortable[typ] = true
		}
	}
	return len(p.sortable)
}

func (p *Package) lint(rules []Rule, config Config, failures chan Failure) error {
	doneSortable := timing.Track(p.logger, "scan-sortable")
	sortable := p.scanSortable()
	if timing.Enabled(p.logger) {
		doneSortable("sortable", sortable)
	}

	var eg errgroup.Group
	for _, file := range p.Files() {
		eg.Go(func() error {
			return file.lint(rules, config, failures)
		})
	}

	return eg.Wait()
}

// IsAtLeastGoVersion returns true if the Go version for this package is v or higher, false otherwise.
func (p *Package) IsAtLeastGoVersion(v *goversion.Version) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.goVersion.GreaterThanOrEqual(v)
}

// GoVersion returns the Go version for this package.
func (p *Package) GoVersion() *goversion.Version {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.goVersion
}

func getSortableMethodFlagForFunction(fn *ast.FuncDecl) sortableMethodsFlags {
	switch {
	case astutils.FuncSignatureIs(fn, "Len", []string{}, []string{"int"}):
		return bfLen
	case astutils.FuncSignatureIs(fn, "Less", []string{"int", "int"}, []string{"bool"}):
		return bfLess
	case astutils.FuncSignatureIs(fn, "Swap", []string{"int", "int"}, []string{}):
		return bfSwap
	default:
		return 0
	}
}
