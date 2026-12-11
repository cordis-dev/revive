package fixtures

import (
	"context"
	"log"
	"sync"

	"golang.org/x/sync/errgroup"
)

// Cases goroutine-leak tells apart with type information, where the syntax alone cannot.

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

const one = 1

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

type errPool struct{ g *errgroup.Group }

func (p *errPool) Wait() error { return p.g.Wait() }

// p.Wait returns the result of a Wait that may wait for the sender, so it waits too.
func returnedWaitWrapper(p *errPool) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() {
		c <- 1
	}()
	go func() {
		defer close(done)
		_ = p.Wait()
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}
