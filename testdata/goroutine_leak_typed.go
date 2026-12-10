package fixtures

import (
	"context"
	"log"
	"sync"
)

// Cases goroutine-leak-typed tells apart with type information, where goroutine-leak only sees the syntax.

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
