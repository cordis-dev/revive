package lint

import (
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// exportImporter imports packages from their compiled export data, finding them as [importer.Default] does,
// with two differences:
//   - [importBatch.prefetch] finds the export data of all the standard library packages the linted packages import,
//     and of the packages they depend on, with one go list call; [importer.Default] starts one go list for each of them,
//     which costs about a quarter of a second each;
//   - it keeps the packages it imported for the rest of the process, so each one is read once, not once per type check.
//
// It is safe for concurrent use. Packages type-checked at the same time run their go list calls at the same time:
// one waits for another only when it needs export data the other is still looking up.
type exportImporter struct {
	mu      sync.Mutex              // guards exports, and gc, whose package cache is not safe for concurrent use
	gc      types.Importer          // reads the export data open returns
	exports map[string]*exportEntry // by canonical import path
	// located caches findPackage by packageKey.
	located sync.Map
	// build finds packages as build.Default does, with the symbolic links of the directories it compares resolved
	// once per run: on Windows, resolving them costs more than the rest of a lookup, and each lookup compares the
	// directory of the importing file with GOROOT and GOPATH.
	build    build.Context
	resolved sync.Map // a func() string returning filepath.EvalSymlinks, by path
}

// packageKey is an import path and the directory of the file importing it.
type packageKey struct{ path, dir string }

// exportEntry is the export data file of a package, once found is closed: "" if there is none.
type exportEntry struct {
	found chan struct{}
	file  string
}

// sharedImporter returns the importer every type check uses. It is made at the first type check, not when the
// package is initialized, so that it finds packages as [build.Default] is set by then, as [importer.Default] does
// for each import: a program embedding revive may set [build.Default] before it lints.
var sharedImporter = sync.OnceValue(newExportImporter)

func newExportImporter() *exportImporter {
	imp := &exportImporter{exports: map[string]*exportEntry{}, build: build.Default}
	imp.build.HasSubdir = imp.hasSubdir
	imp.gc = importer.ForCompiler(token.NewFileSet(), "gc", imp.open)
	return imp
}

// Import implements [types.Importer].
func (imp *exportImporter) Import(path string) (*types.Package, error) {
	return imp.ImportFrom(path, "", 0)
}

// ImportFrom implements [types.ImporterFrom].
func (imp *exportImporter) ImportFrom(path, dir string, _ types.ImportMode) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	pkg := imp.locate(path, dir)
	imp.listExports([]*build.Package{pkg})
	imp.mu.Lock()
	entry := imp.exports[pkg.ImportPath]
	imp.mu.Unlock()
	<-entry.found
	if entry.file == "" {
		return nil, fmt.Errorf("can't find import: %q", path)
	}
	imp.mu.Lock()
	defer imp.mu.Unlock()
	return imp.gc.Import(pkg.ImportPath)
}

// locate returns findPackage(path, dir), found once per run.
func (imp *exportImporter) locate(path, dir string) *build.Package {
	// Cleaned, as findPackage cleans it: go/types passes the directory of a file name as given, such as ./a,
	// where [importBatch.add] has a.
	key := packageKey{path, filepath.Clean(dir)}
	if cached, ok := imp.located.Load(key); ok {
		pkg, _ := cached.(*build.Package)
		return pkg
	}
	pkg := imp.findPackage(path, dir)
	imp.located.Store(key, pkg)
	return pkg
}

// listExports finds the export data files of those of packages not looked up yet: for those in the standard library,
// with one go list call run in GOROOT, as [importer.Default] runs it. The call also lists the packages they depend on,
// which costs little more, so that later packages importing them start no go list.
func (imp *exportImporter) listExports(packages []*build.Package) {
	imp.mu.Lock()
	listed := map[string]*exportEntry{}
	var args []string
	for _, pkg := range packages {
		if _, known := imp.exports[pkg.ImportPath]; known {
			continue
		}
		entry := &exportEntry{found: make(chan struct{})}
		imp.exports[pkg.ImportPath] = entry
		switch {
		case pkg.PkgObj == "" && pkg.Goroot && pkg.Dir != "":
			listed[pkg.ImportPath] = entry
			// An import path, not the directory importer.Default passes: go list maps each directory back to
			// its import path first, which takes it longer than the rest of the call. ImportPath is canonical,
			// as vendor/golang.org/x/net/... for the packages the standard library vendors, which go list accepts.
			args = append(args, pkg.ImportPath)
		case pkg.PkgObj != "":
			// A compiled package outside the standard library, as installed in GOPATH mode.
			entry.file = compiledFile(pkg.PkgObj)
			close(entry.found)
		default:
			close(entry.found)
		}
	}
	imp.mu.Unlock()
	if len(args) == 0 {
		return
	}
	defer func() {
		for _, entry := range listed {
			close(entry.found)
		}
	}()
	// The command is GOROOT's go, and its arguments are import paths of packages go/build found in GOROOT.
	args = append([]string{"list", "-e", "-export", "-deps", "-f", "{{.ImportPath}}\t{{.Export}}"}, args...)
	cmd := exec.CommandContext(context.Background(), filepath.Join(imp.build.GOROOT, "bin", "go"), args...) //nolint:gosec // G204: see above
	cmd.Dir = imp.build.GOROOT
	cmd.Env = append(os.Environ(), "PWD="+cmd.Dir, "GOROOT="+imp.build.GOROOT)
	output, err := cmd.Output()
	if err != nil {
		// Every package listed is kept as having no export data for the rest of the process, on purpose: looking them
		// up again one by one would start a go list for each import whenever go list fails, such as with a broken Go
		// installation, which costs far more than the type information lost.
		return
	}
	deps := map[string]string{}
	for line := range strings.Lines(string(output)) {
		path, file, ok := strings.Cut(strings.TrimSpace(line), "\t")
		switch {
		case !ok || file == "":
		case listed[path] != nil:
			listed[path].file = file
		default:
			deps[path] = file
		}
	}
	imp.mu.Lock()
	defer imp.mu.Unlock()
	for path, file := range deps {
		if _, known := imp.exports[path]; !known {
			entry := &exportEntry{found: make(chan struct{}), file: file}
			close(entry.found)
			imp.exports[path] = entry
		}
	}
}

// open returns the export data of the package with canonical import path, for imp.gc,
// which calls it with imp.mu held once the package's export data is found.
func (imp *exportImporter) open(path string) (io.ReadCloser, error) {
	entry := imp.exports[path]
	if entry == nil || entry.file == "" {
		return nil, fmt.Errorf("can't find import: %q", path)
	}
	return os.Open(entry.file)
}

// findPackage locates the package path names in dir as [importer.Default] does: without starting the go command,
// so packages outside the standard library are found only as compiled files in GOPATH.
func (imp *exportImporter) findPackage(path, dir string) *build.Package {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if build.IsLocalImport(path) {
		// importer.Default looks for a relative import only as a compiled file next to the importing one.
		file := filepath.Join(dir, path)
		return &build.Package{ImportPath: file, PkgObj: file + ".a"}
	}
	// The error is not needed: pkg.Dir and pkg.PkgObj tell what was found.
	pkg, _ := imp.build.Import(path, dir, build.FindOnly|build.AllowBinary)
	return pkg
}

// hasSubdir reports whether dir is within root, as go/build does when [build.Context.HasSubdir] is nil, and if so
// returns the slash-separated path of dir relative to root.
func (imp *exportImporter) hasSubdir(root, dir string) (string, bool) {
	if rel, ok := lexicalSubdir(root, dir); ok {
		return rel, ok
	}
	rootSym, dirSym := imp.evalSymlinks(root), imp.evalSymlinks(dir)
	if rel, ok := lexicalSubdir(rootSym, dir); ok {
		return rel, ok
	}
	if rel, ok := lexicalSubdir(root, dirSym); ok {
		return rel, ok
	}
	return lexicalSubdir(rootSym, dirSym)
}

// evalSymlinks returns [filepath.EvalSymlinks] of path, or "" if it fails, resolved once per run: lookups started
// at the same time share one resolution of each path, instead of each finding none cached and resolving it.
func (imp *exportImporter) evalSymlinks(path string) string {
	cached, ok := imp.resolved.Load(path)
	if !ok {
		cached, _ = imp.resolved.LoadOrStore(path, sync.OnceValue(func() string {
			resolved, _ := filepath.EvalSymlinks(path)
			return resolved
		}))
	}
	resolve, _ := cached.(func() string)
	return resolve()
}

// lexicalSubdir reports whether dir is within root without resolving symbolic links, and if so returns
// the slash-separated path of dir relative to root.
func lexicalSubdir(root, dir string) (string, bool) {
	root = filepath.Clean(root)
	if !strings.HasSuffix(root, string(filepath.Separator)) {
		root += string(filepath.Separator)
	}
	rel, ok := strings.CutPrefix(filepath.Clean(dir), root)
	if !ok {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// compiledFile returns the compiled package file for pkgObj, trying the extensions [importer.Default] tries,
// or "" if there is none.
func compiledFile(pkgObj string) string {
	noext := strings.TrimSuffix(pkgObj, ".a")
	for _, ext := range []string{".a", ".o"} {
		if info, err := os.Stat(noext + ext); err == nil && !info.IsDir() {
			return noext + ext
		}
	}
	return ""
}

// importBatch collects the imports of the packages one [Linter.Lint] call lints, so that the first type check finds
// the export data of all of them with one go list call: type checks starting at the same time would each start one,
// which costs as much as the type checks themselves.
type importBatch struct {
	mu      sync.Mutex
	imports map[packageKey]bool
	pending int           // packages yet to add their imports
	added   chan struct{} // closed once pending is 0
	once    sync.Once
}

func newImportBatch(packages int) *importBatch {
	b := &importBatch{imports: map[packageKey]bool{}, pending: packages, added: make(chan struct{})}
	if packages == 0 {
		close(b.added)
	}
	return b
}

// add records the imports of the files of one package: each package of the batch calls it once, after parsing,
// with no files if it has none to lint.
func (b *importBatch) add(fset *token.FileSet, files []*ast.File) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, file := range files {
		dir := filepath.Dir(fset.Position(file.Package).Filename)
		for _, spec := range file.Imports {
			if path, err := strconv.Unquote(spec.Path.Value); err == nil && path != "unsafe" && path != "C" {
				b.imports[packageKey{path, dir}] = true
			}
		}
	}
	b.pending--
	if b.pending == 0 {
		close(b.added)
	}
}

// prefetch waits until every package added its imports, then finds the export data of all of them, once.
func (b *importBatch) prefetch(imp *exportImporter) {
	<-b.added
	b.once.Do(func() {
		// Each locate takes about a millisecond, mostly waiting on the file system, and a run has hundreds of them:
		// they run at the same time, as they did when each package located its own imports.
		keys := slices.Collect(maps.Keys(b.imports))
		packages := make([]*build.Package, len(keys))
		var wg sync.WaitGroup
		for i, key := range keys {
			wg.Go(func() { packages[i] = imp.locate(key.path, key.dir) })
		}
		wg.Wait()
		imp.listExports(packages)
	})
}
