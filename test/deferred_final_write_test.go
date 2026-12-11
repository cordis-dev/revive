package test_test

import (
	"testing"

	"github.com/mgechev/revive/rule"
)

func TestDeferredFinalWrite(t *testing.T) {
	testRule(t, "deferred_final_write", &rule.DeferredFinalWriteRule{})
}

func TestDeferredFinalWriteSyntax(t *testing.T) {
	testRule(t, "deferred_final_write_syntax", &rule.DeferredFinalWriteRule{})
}

func TestDeferredFinalWriteLitVar(t *testing.T) {
	testRule(t, "deferred_final_write_lit_var", &rule.DeferredFinalWriteRule{})
}
