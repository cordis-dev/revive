package test_test

import (
	"testing"

	"github.com/mgechev/revive/rule"
)

func TestGoroutineLeak(t *testing.T) {
	testRule(t, "goroutine_leak", &rule.GoroutineLeakRule{})
}

func TestGoroutineLeakMain(t *testing.T) {
	testRule(t, "goroutine_leak_main", &rule.GoroutineLeakRule{})
}

func TestGoroutineLeakTyped(t *testing.T) {
	testRule(t, "goroutine_leak_typed", &rule.GoroutineLeakTypedRule{})
}

func TestGoroutineLeakTypedMain(t *testing.T) {
	testRule(t, "goroutine_leak_main", &rule.GoroutineLeakTypedRule{})
}
