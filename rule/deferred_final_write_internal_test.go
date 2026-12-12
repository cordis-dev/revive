package rule

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"testing"

	"github.com/mgechev/revive/internal/astutils"
)

// TestDeferredFinalWriteWithoutTypes checks the writers the rule finds from the syntax when no type information
// is available at all, as when the Go toolchain is missing.
func TestDeferredFinalWriteWithoutTypes(t *testing.T) {
	const src = `package p

import (
	"archive/tar"
	"archive/zip"
	gz "compress/gzip"
	"io"
	"os"
)

func archive(w io.Writer) error {
	gw, err := gz.NewWriterLevel(w, gz.BestSpeed)
	if err != nil {
		return err
	}
	defer gw.Close()
	tw := tar.NewWriter(gw)
	defer tw.Close()
	var zw = zip.NewWriter(w)
	defer zw.Close()
	f, err := os.Create("a")
	if err != nil {
		return err
	}
	defer f.Close()
	gr, err := gz.NewReader(f)
	if err != nil {
		return err
	}
	defer gr.Close()
	return nil
}
`
	file, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	decl, ok := file.Decls[1].(*ast.FuncDecl)
	if !ok {
		t.Fatalf("declaration %T, want a function", file.Decls[1])
	}
	finder := &finalWriteFinder{info: &types.Info{}, imports: astutils.ImportPathsByName(file)}
	finder.checkBody(decl.Type, decl.Body)

	got := make([]string, 0, len(finder.failures))
	for _, failure := range finder.failures {
		got = append(got, astutils.GoFmt(failure.Node))
	}
	want := []string{"gw.Close()", "tw.Close()", "zw.Close()"}
	if !slices.Equal(got, want) {
		t.Errorf("reported %q, want %q", got, want)
	}
}
