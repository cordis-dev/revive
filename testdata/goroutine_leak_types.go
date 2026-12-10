package fixtures

import (
	"context"
	"log"
	"sync"
)

// Cases goroutine-leak tells apart with type information, where the syntax alone cannot.

type intChan chan int

func namedChannelType(ctx context.Context) int {
	c := make(intChan)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		c <- 1
	}()
	select {
	case <-ctx.Done():
		return 0
	case v := <-c:
		return v
	}
}

type buffered chan int

func namedBufferedType(ctx context.Context) int {
	c := make(buffered, 1)
	go func() {
		c <- 1
	}()
	select {
	case <-ctx.Done():
		return 0
	case v := <-c:
		return v
	}
}

const (
	zero = 0
	one  = 1
)

func constantZeroSize(ctx context.Context) int {
	c := make(chan int, zero)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		c <- 1
	}()
	select {
	case <-ctx.Done():
		return 0
	case v := <-c:
		return v
	}
}

func constantNonZeroSize(ctx context.Context) int {
	c := make(chan int, one)
	go func() {
		c <- 1
	}()
	select {
	case <-ctx.Done():
		return 0
	case v := <-c:
		return v
	}
}

// The process exits in the other case, so the blocked sender does not outlive it.
func loggerFatalExits(ctx context.Context, logger *log.Logger) int {
	c := make(chan int)
	go func() {
		c <- 1
	}()
	select {
	case <-ctx.Done():
		logger.Fatal("canceled")
	case v := <-c:
		return v
	}
	return 0
}

type fakeLogger struct{}

func (fakeLogger) Fatal(...any) {}

func namesakeFatalReturns(ctx context.Context, logger fakeLogger) int {
	c := make(chan int)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		c <- 1
	}()
	select {
	case <-ctx.Done():
		logger.Fatal("canceled")
	case v := <-c:
		return v
	}
	return 0
}

// cmd.Wait is not sync.WaitGroup.Wait: it does not wait for the goroutine sending on c, so the done case leaks it.
func unrelatedWait(cmd interface{ Wait() error }) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cmd.Wait()
	}()
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-done case; make c buffered or select on cancellation in the sender/
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

// wg.Wait waits for the sender, which has sent on c once done is closed.
func waitGroupWait() int {
	c := make(chan int)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		wg.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type workers struct{ sync.WaitGroup }

// w.Wait is sync.WaitGroup.Wait promoted through embedding, so it waits for the sender as wg.Wait does.
func embeddedWaitGroupWait() int {
	c := make(chan int)
	done := make(chan struct{})
	var w workers
	w.Add(1)
	go func() {
		defer w.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		w.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type pool struct{ wg sync.WaitGroup }

func (p *pool) Wait() { p.wg.Wait() }

// p.Wait calls sync.WaitGroup.Wait, so it waits for the sender as wg.Wait does.
func wrappedWaitGroupWait() int {
	c := make(chan int)
	done := make(chan struct{})
	var p pool
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type asyncPool struct{ wg sync.WaitGroup }

func (p *asyncPool) Wait() { go p.wg.Wait() }

// p.Wait starts the wait in another goroutine and returns at once, so the done case leaks the sender.
func waitInGoroutineWrapper() int {
	c := make(chan int)
	done := make(chan struct{})
	var p asyncPool
	p.wg.Add(1)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-done case; make c buffered or select on cancellation in the sender/
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type deferPool struct{ wg sync.WaitGroup }

func (p *deferPool) Wait() { defer func() { p.wg.Wait() }() }

// p.Wait waits in a deferred function literal, which runs before it returns.
func waitInDeferredLiteralWrapper() int {
	c := make(chan int)
	done := make(chan struct{})
	var p deferPool
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type idlePool struct{ wg sync.WaitGroup }

func (*idlePool) Wait() {}

// p.Wait does not wait at all, so the done case leaks the sender.
func nonWaitingWrapper() int {
	c := make(chan int)
	done := make(chan struct{})
	var p idlePool
	p.wg.Add(1)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-done case; make c buffered or select on cancellation in the sender/
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type waiter interface{ Wait() }

// w can hold a *sync.WaitGroup, so its Wait may wait for the sender.
func interfaceWait(w waiter) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() {
		c <- 1
	}()
	go func() {
		defer close(done)
		w.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

// w can be a *sync.WaitGroup, so its Wait may wait for the sender.
func typeParamWait[W waiter](w W) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() {
		c <- 1
	}()
	go func() {
		defer close(done)
		w.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type service struct{ *log.Logger }

// s.Fatal is log.Logger.Fatal promoted through embedding, so the process exits in the other case.
func embeddedLoggerFatalExits(ctx context.Context, s service) int {
	c := make(chan int)
	go func() {
		c <- 1
	}()
	select {
	case <-ctx.Done():
		s.Fatal("canceled")
	case v := <-c:
		return v
	}
	return 0
}

type helperPool struct{ wg sync.WaitGroup }

func (p *helperPool) Wait() { p.waitAll() }

func (p *helperPool) waitAll() { p.wg.Wait() }

// p.Wait calls sync.WaitGroup.Wait through a helper of the package, so it waits for the sender as wg.Wait does.
func waitThroughHelper() int {
	c := make(chan int)
	done := make(chan struct{})
	var p helperPool
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type literalPool struct{ wg sync.WaitGroup }

func (p *literalPool) Wait() { func() { p.wg.Wait() }() }

// p.Wait waits in a function literal it calls on the spot, which runs before it returns.
func waitInCalledLiteralWrapper() int {
	c := make(chan int)
	done := make(chan struct{})
	var p literalPool
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

// w can hold a *sync.WaitGroup, which has every method of the interface, so its Wait may wait for the sender.
func waitGroupInterfaceWait(w interface {
	Add(delta int)
	Done()
	Wait()
}) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() {
		c <- 1
	}()
	go func() {
		defer close(done)
		w.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type startWaiter interface {
	waiter
	Start()
}

// w cannot hold a *sync.WaitGroup, which has no Start method, so its Wait does not wait for the sender.
func nonWaitGroupInterfaceWait(w startWaiter) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-done case; make c buffered or select on cancellation in the sender/
		c <- 1
	}()
	go func() {
		defer close(done)
		w.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

// Wait(...int) is not the Wait method of a *sync.WaitGroup, so it does not wait for the sender.
func variadicInterfaceWait(w interface{ Wait(...int) }) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-done case; make c buffered or select on cancellation in the sender/
		c <- 1
	}()
	go func() {
		defer close(done)
		w.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type conditionalPool struct {
	wg         sync.WaitGroup
	shouldWait bool
}

func (p *conditionalPool) Wait() {
	if p.shouldWait {
		p.wg.Wait()
	}
}

// p.Wait returns at once when shouldWait is false, so the done case leaks the sender.
func conditionalWaitWrapper() int {
	c := make(chan int)
	done := make(chan struct{})
	var p conditionalPool
	p.wg.Add(1)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-done case; make c buffered or select on cancellation in the sender/
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type earlyReturnPool struct {
	wg      sync.WaitGroup
	started bool
}

func (p *earlyReturnPool) Wait() {
	if !p.started {
		return
	}
	p.wg.Wait()
}

// p.Wait can return before it waits, so the done case leaks the sender.
func earlyReturnWaitWrapper() int {
	c := make(chan int)
	done := make(chan struct{})
	var p earlyReturnPool
	p.wg.Add(1)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-done case; make c buffered or select on cancellation in the sender/
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type checkedPool struct {
	wg     sync.WaitGroup
	closed bool
	busy   bool
}

func (p *checkedPool) Wait() {
	if p.closed {
		panic("wait on a closed pool")
	}
	if p.busy {
		p.wg.Wait()
	} else {
		p.wg.Wait()
	}
}

// Every path through p.Wait that returns waits: the other one panics.
func waitOnEveryReturnWrapper() int {
	c := make(chan int)
	done := make(chan struct{})
	var p checkedPool
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type parenLiteralPool struct{ wg sync.WaitGroup }

func (p *parenLiteralPool) Wait() { (func() { p.wg.Wait() })() }

// p.Wait waits in a parenthesized function literal it calls on the spot.
func waitInParenthesizedLiteralWrapper() int {
	c := make(chan int)
	done := make(chan struct{})
	var p parenLiteralPool
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

type waitOptions struct{ Wait func() }

// o.Wait is a field of type func(), which can hold wg.Wait, so it may wait for the sender.
func waitFuncFieldWait() int {
	c := make(chan int)
	done := make(chan struct{})
	var wg sync.WaitGroup
	o := waitOptions{Wait: wg.Wait}
	wg.Add(1)
	go func() {
		defer wg.Done()
		c <- 1
	}()
	go func() {
		defer close(done)
		o.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

// The type terms of the constraint rule out a *sync.WaitGroup, and idlePool.Wait returns at once.
func typeTermWait[W interface {
	*idlePool
	Wait()
}](w W) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-done case; make c buffered or select on cancellation in the sender/
		c <- 1
	}()
	go func() {
		defer close(done)
		w.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

// A *sync.WaitGroup is one of the type terms of the constraint, so w.Wait may wait for the sender.
func waitGroupTypeTermWait[W interface {
	*idlePool | *sync.WaitGroup
	Wait()
}](w W) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() {
		c <- 1
	}()
	go func() {
		defer close(done)
		w.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}
