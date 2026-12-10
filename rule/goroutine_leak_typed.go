package rule

import "github.com/mgechev/revive/lint"

// GoroutineLeakTypedRule is the goroutine-leak rule using type information where goroutine-leak guesses from the syntax:
// which function a call reaches, whether a make call makes an unbuffered channel, which calls exit the process,
// and whether a Wait method is [sync.WaitGroup.Wait]. It type-checks a package only when one of its functions
// starts a goroutine and calls make.
type GoroutineLeakTypedRule struct{}

// Apply applies the rule to given file.
func (*GoroutineLeakTypedRule) Apply(file *lint.File, _ lint.Arguments) []lint.Failure {
	return findGoroutineLeaks(file, true)
}

// Name returns the rule name.
func (*GoroutineLeakTypedRule) Name() string {
	return "goroutine-leak-typed"
}
