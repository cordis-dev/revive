package rule_test

import (
	"go/version"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	gopackages "golang.org/x/tools/go/packages"

	"github.com/mgechev/revive/rule"
)

func TestAllStdNamesMatchInstalledGo(t *testing.T) {
	// A newer Go is checked too, so that packages it adds make the test fail until AllStdNames is updated.
	if lang := version.Lang(runtime.Version()); version.Compare(lang, rule.AllStdNamesGoVersion) < 0 {
		t.Skipf("allStdNames was taken from %s, the installed Go is older: %s", rule.AllStdNamesGoVersion, lang)
	}

	// The host std list depends on cgo, and syscall/js only exists for js/wasm.
	envs := [][]string{
		{"CGO_ENABLED=1"},
		{"GOOS=js", "GOARCH=wasm"},
	}
	want := map[string]string{}
	for _, env := range envs {
		pkgs, err := gopackages.Load(&gopackages.Config{Mode: gopackages.NeedName, Env: append(os.Environ(), env...)}, "std")
		if err != nil {
			t.Fatal(err)
		}
		for _, pkg := range pkgs {
			segments := strings.Split(pkg.PkgPath, "/")
			if slices.Contains(segments, "internal") || slices.Contains(segments, "vendor") {
				continue
			}
			if existing, ok := want[pkg.Name]; !ok || pkg.PkgPath < existing {
				want[pkg.Name] = pkg.PkgPath
			}
		}
	}

	for name, path := range want {
		if rule.AllStdNames[name] != path {
			t.Errorf("allStdNames[%q] = %q, want %q: update allStdNames and allStdNamesGoVersion", name, rule.AllStdNames[name], path)
		}
	}
	for name := range rule.AllStdNames {
		if _, ok := want[name]; !ok {
			t.Errorf("allStdNames has %q, which the installed Go does not: update allStdNames and allStdNamesGoVersion", name)
		}
	}
}

func TestCommonStdNamesAreStdNames(t *testing.T) {
	for name := range rule.CommonStdNames {
		if _, ok := rule.AllStdNames[name]; !ok {
			t.Errorf("commonStdNames has %q, which allStdNames does not", name)
		}
	}
}
