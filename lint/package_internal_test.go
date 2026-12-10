package lint

import (
	"go/ast"
	"go/token"
	"testing"
)

// TestPackage_TypeCheck_externalTestPackage checks that a directory holding a package and its external test package
// gets type information for the files of both, not only for those of the package whose file came first.
func TestPackage_TypeCheck_externalTestPackage(t *testing.T) {
	sources := map[string]string{
		"a.go":      "package x\n\nvar A = 1\n",
		"b.go":      "package x\n\nvar B = \"b\"\n",
		"a_test.go": "package x_test\n\nvar C = 1.5\n",
		// A generator, sorted before x by its package name.
		"gen.go": "//go:build ignore\n\npackage main\n\nvar D = 'd'\n",
	}
	wantTypes := map[string]string{"A": "int", "B": "string", "C": "float64", "D": "rune"}

	for range 10 { // the files are kept in a map, so a wrong order shows up in some runs only
		pkg := &Package{fset: token.NewFileSet(), files: map[string]*File{}}
		for name, src := range sources {
			file, err := NewFile(name, []byte(src), pkg)
			if err != nil {
				t.Fatal(err)
			}
			pkg.files[name] = file
		}
		if err := pkg.TypeCheck(); err != nil {
			t.Fatalf("TypeCheck() = %v", err)
		}

		for _, file := range pkg.files {
			for _, decl := range file.AST.Decls {
				genDecl, _ := decl.(*ast.GenDecl)
				for _, spec := range genDecl.Specs {
					valueSpec, _ := spec.(*ast.ValueSpec)
					name := valueSpec.Names[0]
					obj := pkg.TypesInfo().Defs[name]
					if obj == nil || obj.Type().String() != wantTypes[name.Name] {
						t.Fatalf("type of %s = %v, want %s", name.Name, obj, wantTypes[name.Name])
					}
				}
			}
		}
		if got := pkg.TypesPkg().Name(); got != "x" {
			t.Fatalf("TypesPkg().Name() = %q, want x", got)
		}
		if got := pkg.typesPkgOf("x_test").Name(); got != "x_test" {
			t.Fatalf("typesPkgOf(x_test).Name() = %q, want x_test", got)
		}
	}
}

// TestPackage_TypeCheck_generatorTie checks that a generator in package main is not taken for the package
// when both declare as many files.
func TestPackage_TypeCheck_generatorTie(t *testing.T) {
	sources := map[string]string{
		"x.go":   "package x\n\nvar A = 1\n",
		"gen.go": "//go:build ignore\n\npackage main\n\nvar D = 'd'\n",
	}
	pkg := &Package{fset: token.NewFileSet(), files: map[string]*File{}}
	for name, src := range sources {
		file, err := NewFile(name, []byte(src), pkg)
		if err != nil {
			t.Fatal(err)
		}
		pkg.files[name] = file
	}
	if err := pkg.TypeCheck(); err != nil {
		t.Fatalf("TypeCheck() = %v", err)
	}
	if got := pkg.TypesPkg().Name(); got != "x" {
		t.Fatalf("TypesPkg().Name() = %q, want x", got)
	}
}
