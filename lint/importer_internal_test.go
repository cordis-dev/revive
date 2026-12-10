package lint

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"testing"
)

func TestExportImporter(t *testing.T) {
	fset := token.NewFileSet()
	dir := t.TempDir()
	src := `package p

import (
	"fmt"
	"net/http"
	"sync"
	"unsafe"

	"example.com/not/found"
)

var (
	_ = fmt.Sprint
	_ http.Client
	_ unsafe.Pointer
	_ = found.X
	WG sync.WaitGroup
)
`
	file, err := parser.ParseFile(fset, filepath.Join(dir, "p.go"), src, 0)
	if err != nil {
		t.Fatal(err)
	}

	imp := newExportImporter()
	batch := newImportBatch(1)
	batch.add(fset, []*ast.File{file})
	batch.prefetch(imp)
	// io is not imported, but fmt depends on it: the same go list call finds it.
	for _, path := range []string{"fmt", "net/http", "sync", "io"} {
		if entry := imp.exports[path]; entry == nil || entry.file == "" {
			t.Errorf("prefetch found no export data for %q", path)
		}
	}

	t.Run("imports each package once", func(t *testing.T) {
		first, err := imp.ImportFrom("net/http", dir, 0)
		if err != nil {
			t.Fatal(err)
		}
		if first.Path() != "net/http" || !first.Complete() {
			t.Errorf("ImportFrom(net/http) = %q, complete %v; want the complete net/http", first.Path(), first.Complete())
		}
		second, err := imp.ImportFrom("net/http", dir, 0)
		if err != nil {
			t.Fatal(err)
		}
		if first != second {
			t.Error("ImportFrom(net/http) read the package again instead of reusing it")
		}
	})

	t.Run("unsafe", func(t *testing.T) {
		pkg, err := imp.ImportFrom("unsafe", dir, 0)
		if err != nil || pkg != types.Unsafe {
			t.Errorf("ImportFrom(unsafe) = %v, %v; want types.Unsafe", pkg, err)
		}
	})

	t.Run("package outside the standard library is not found", func(t *testing.T) {
		if _, err := imp.ImportFrom("example.com/not/found", dir, 0); err == nil {
			t.Error("ImportFrom(example.com/not/found) found a package")
		}
	})

	t.Run("relative import is found as a compiled file next to the importing one", func(t *testing.T) {
		data, err := os.ReadFile(imp.exports["sync"].file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "x.a"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		pkg, err := imp.ImportFrom("./x", dir, 0)
		if err != nil || pkg.Scope().Lookup("WaitGroup") == nil {
			t.Errorf("ImportFrom(./x) = %v, %v; want the package compiled in x.a", pkg, err)
		}
		if _, err := imp.ImportFrom("./x", t.TempDir(), 0); err == nil {
			t.Error("ImportFrom(./x) in a directory without x.a found a package")
		}
	})

	t.Run("type check resolves standard library types", func(t *testing.T) {
		info := &types.Info{Defs: map[*ast.Ident]types.Object{}}
		config := &types.Config{Error: func(error) {}, Importer: imp}
		_, _ = config.Check("p", fset, []*ast.File{file}, info) // found.X does not resolve
		var wg types.Object
		for ident, obj := range info.Defs {
			if ident.Name == "WG" {
				wg = obj
			}
		}
		if wg == nil || wg.Type().String() != "sync.WaitGroup" {
			t.Errorf("type of WG = %v, want sync.WaitGroup", wg)
		}
	})
}

func TestImportBatch(t *testing.T) {
	fset := token.NewFileSet()
	dir := t.TempDir()
	parse := func(name, src string) []*ast.File {
		t.Helper()
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		return []*ast.File{file}
	}

	imp := newExportImporter()
	batch := newImportBatch(3)
	batch.add(fset, parse("a.go", `package a; import "strings"`))
	batch.add(fset, parse("b.go", `package b; import "bufio"`))
	select {
	case <-batch.added:
		t.Fatal("prefetch would not wait for the third package")
	default:
	}
	batch.add(nil, nil) // the third package has nothing to lint
	select {
	case <-batch.added:
	default:
		t.Fatal("prefetch would still wait once every package added its imports")
	}
	batch.prefetch(imp)
	for _, path := range []string{"strings", "bufio"} {
		if entry := imp.exports[path]; entry == nil || entry.file == "" {
			t.Errorf("prefetch found no export data for %q", path)
		}
	}

	t.Run("empty batch does not wait", func(_ *testing.T) {
		newImportBatch(0).prefetch(imp)
	})
}

func TestExportImporter_hasSubdir(t *testing.T) {
	root := t.TempDir()
	imp := newExportImporter()
	for _, tc := range []struct {
		dir  string
		rel  string
		isIn bool
	}{
		{dir: filepath.Join(root, "a", "b"), rel: "a/b", isIn: true},
		{dir: root, rel: "", isIn: false},
		{dir: root + "x", rel: "", isIn: false},
		{dir: filepath.Dir(root), rel: "", isIn: false},
	} {
		if rel, isIn := imp.hasSubdir(root, tc.dir); rel != tc.rel || isIn != tc.isIn {
			t.Errorf("hasSubdir(%q, %q) = %q, %v; want %q, %v", root, tc.dir, rel, isIn, tc.rel, tc.isIn)
		}
	}
}
