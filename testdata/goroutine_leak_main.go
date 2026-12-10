package main

import (
	"fmt"
	"time"
)

func work() int { return 1 }

// Returning from main exits the process, so a sender main leaves blocked does not outlive anything.
func main() {
	c := make(chan int)
	go func() { c <- work() }()
	select {
	case v := <-c:
		fmt.Println(v)
	case <-time.After(time.Second):
		fmt.Println("timeout")
	}

	first := make(chan int)
	for range 3 {
		go func() { first <- work() }()
	}
	fmt.Println(<-first)

	// Senders started in a loop on a channel made again on each pass pile up.
	for range 3 {
		g := make(chan int)
		for range 3 {
			go func() { g <- work() }() // MATCH /goroutines started in a loop send on unbuffered channel g, but g is received only once; every sender but the one received from blocks forever/
		}
		fmt.Println(<-g)
	}

	// A channel made again on each pass leaves one more blocked sender behind every time.
	for range 3 {
		r := make(chan int)
		go func() { r <- work() }() // MATCH /goroutine can block forever sending on unbuffered channel r once the select takes the <-time.After(time.Second) case; make r buffered or select on cancellation in the sender/
		select {
		case v := <-r:
			fmt.Println(v)
		case <-time.After(time.Second):
			fmt.Println("timeout")
		}
	}
}

// Other functions of package main can be called many times: their leaks pile up.
func fetch() int {
	c := make(chan int)
	go func() { c <- work() }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-time.After(time.Second) case; make c buffered or select on cancellation in the sender/
	select {
	case v := <-c:
		return v
	case <-time.After(time.Second):
		return 0
	}
}
