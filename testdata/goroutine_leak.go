package fixtures

import (
	"context"
	"errors"
	"flag"
	"log"
	stdlog "log"
	"sync"
	"time"
)

type result struct {
	b   []byte
	err error
}

func work(context.Context) ([]byte, error) { return nil, errors.New("x") }

func cancelBeforeResult(ctx context.Context) {
	ch := make(chan result)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel ch once the select takes the <-ctx.Done() case; make ch buffered or select on cancellation in the sender/
		defer func() {
			if recover() != nil {
				ch <- result{err: errors.New("panic")}
			}
		}()
		b, err := work(ctx)
		if err != nil {
			ch <- result{err: err}
		}
		ch <- result{b: b}
	}()

	select {
	case <-ctx.Done():
		return
	case r := <-ch:
		_ = r
	}
}

type upgrade struct{ lock sync.Mutex }

func (u *upgrade) report(c chan<- error, err error) {
	u.lock.Lock()
	c <- err
	u.lock.Unlock()
}

func (u *upgrade) releasing(c chan<- error) {
	u.report(c, errors.New("done"))
}

func (u *upgrade) watchContext(ctx context.Context, done chan any, c chan<- error) {
	select {
	case <-ctx.Done():
		u.report(c, ctx.Err())
	case <-done:
	}
}

func (u *upgrade) run(ctx context.Context) error {
	rChan := make(chan error)
	ctxChan := make(chan error)
	doneChan := make(chan any)
	defer close(doneChan)
	go u.releasing(rChan)                     // MATCH /goroutine can block forever sending on unbuffered channel rChan once the select takes the err := <-ctxChan case; make rChan buffered or select on cancellation in the sender/
	go u.watchContext(ctx, doneChan, ctxChan) // MATCH /goroutine can block forever sending on unbuffered channel ctxChan once the select takes the err := <-rChan case; make ctxChan buffered or select on cancellation in the sender/

	select {
	case err := <-rChan:
		return err
	case err := <-ctxChan:
		return err
	}
}

func timeout() error {
	c := make(chan error)
	go func() { c <- errors.New("x") }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-time.After(time.Second) case; make c buffered or select on cancellation in the sender/
	select {
	case <-time.After(time.Second):
		return errors.New("timeout")
	case err := <-c:
		return err
	}
}

func hexZeroSize() error {
	c := make(chan error, 0x0)
	go func() { c <- errors.New("x") }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-time.After(time.Second) case; make c buffered or select on cancellation in the sender/
	select {
	case <-time.After(time.Second):
		return errors.New("timeout")
	case err := <-c:
		return err
	}
}

func closureParameter(ctx context.Context) error {
	c := make(chan error, 0)
	go func(prefix string, out chan<- error) { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		out <- errors.New(prefix)
	}("x", c)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func firstResultWins(urls []string) string {
	c := make(chan string)
	for _, url := range urls {
		go func() { c <- url }() // MATCH /goroutines started in a loop send on unbuffered channel c, but c is received only once; every sender but the one received from blocks forever/
	}
	return <-c
}

func oneSenderTwoChannels(ctx context.Context) error {
	errs := make(chan error)
	values := make(chan []byte)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel errs once the select takes the <-ctx.Done() case; make errs buffered or select on cancellation in the sender/
		b, err := work(ctx)
		if err != nil {
			errs <- err
			return
		}
		values <- b
	}()
	select {
	case err := <-errs:
		return err
	case b := <-values:
		_ = b
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func buffered(ctx context.Context) error {
	c := make(chan error, 1)
	go func() { c <- errors.New("x") }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func senderSelects(ctx context.Context) error {
	c := make(chan error)
	go func() {
		select {
		case c <- errors.New("x"):
		case <-ctx.Done():
		}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func plainReceive() error {
	c := make(chan error)
	go func() { c <- errors.New("x") }()
	return <-c
}

func drainedAfterCancel(ctx context.Context) error {
	c := make(chan error)
	go func() { c <- errors.New("x") }()
	select {
	case err := <-c:
		return err
	case <-ctx.Done():
		select {
		case <-c:
		}
		return ctx.Err()
	}
}

func drainedLater(ctx context.Context) error {
	c := make(chan error)
	go func() { c <- errors.New("x") }()
	select {
	case err := <-c:
		return err
	case <-ctx.Done():
	}
	<-c
	return ctx.Err()
}

func selectInLoopKeepsReceiving(ticks <-chan time.Time) error {
	c := make(chan error)
	go func() { c <- errors.New("x") }()
	for {
		select {
		case <-ticks:
			continue
		case err := <-c:
			return err
		}
	}
}

func receivedInLoop(urls []string) []string {
	c := make(chan string)
	for _, url := range urls {
		go func() { c <- url }()
	}
	var all []string
	for range urls {
		all = append(all, <-c)
	}
	return all
}

func escapes(ctx context.Context, sink func(chan error)) error {
	c := make(chan error)
	sink(c)
	go func() { c <- errors.New("x") }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func closedByReceiver(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
}

func drainedByDefer(ctx context.Context) error {
	c := make(chan error)
	defer func() { <-c }()
	go func() { c <- errors.New("x") }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func drainOne(c chan error) bool {
	<-c
	return false
}

func drainedInLoopCondition(ctx context.Context) error {
	c := make(chan error)
	go func() { c <- errors.New("x") }()
	select {
	case <-ctx.Done():
	case err := <-c:
		return err
	}
	for drainOne(c) {
	}
	return ctx.Err()
}

type notifier interface{ notify(c chan error) }

type blockingNotifier struct{}

func (blockingNotifier) notify(c chan error) { c <- nil }

func interfaceMethod(ctx context.Context, n notifier) error {
	c := make(chan error)
	go n.notify(c)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func sendBlocking(c chan error) { c <- nil }

func shadowedFunction(ctx context.Context) error {
	sendBlocking := func(c chan error) {
		select {
		case c <- nil:
		case <-ctx.Done():
		}
	}
	c := make(chan error)
	go sendBlocking(c)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func sendInSelectCase(ctx context.Context, in <-chan int) error {
	c := make(chan error)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		select {
		case <-ctx.Done():
		case <-in:
			c <- nil
		}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func oneSenderBothChannels() ([]byte, error) {
	errs := make(chan error)
	values := make(chan []byte)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel values once the select takes the err := <-errs case; make values buffered or select on cancellation in the sender/
		errs <- errors.New("x")
		values <- nil
	}()
	select {
	case err := <-errs:
		return nil, err
	case b := <-values:
		return b, nil
	}
}

func labeledBreak(ctx context.Context) error {
	c := make(chan error)
	go func() { c <- errors.New("x") }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err := <-c:
			return err
		}
	}
	return nil
}

func firstThenSelectInLoop(urls []string, tick <-chan time.Time) string {
	c := make(chan string)
	for _, url := range urls {
		go func() { c <- url }()
	}
	first := <-c
	for range len(urls) - 1 {
		select {
		case <-c:
		case <-tick:
		}
	}
	return first
}

func breakSelectLabel(tick <-chan time.Time) error {
	c := make(chan error)
	go func() { c <- errors.New("x") }()
	for {
	sel:
		select {
		case <-tick:
			break sel
		case err := <-c:
			return err
		}
	}
}

func breakInnerLoop(tick <-chan time.Time) error {
	c := make(chan error)
	go func() { c <- errors.New("x") }()
	for {
	inner:
		for {
			select {
			case <-tick:
				break inner
			case err := <-c:
				return err
			}
		}
	}
}

func closedOnExit(ctx context.Context) []byte {
	c := make(chan []byte)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b, err := work(ctx)
		if err != nil {
			return
		}
		c <- b
	}()
	select {
	case <-done:
		return nil
	case b := <-c:
		return b
	}
}

func channelPerIteration(urls []string) {
	for range urls {
		c := make(chan error)
		go func() { c <- errors.New("x") }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-time.After(time.Second) case; make c buffered or select on cancellation in the sender/
		select {
		case <-time.After(time.Second):
		case err := <-c:
			_ = err
		}
	}
}

func send1(c chan error) { send2(c) }
func send2(c chan error) { send3(c) }
func send3(c chan error) { c <- nil }

func literalCallsThreeDeep(ctx context.Context) error {
	c := make(chan error)
	go func() { send1(c) }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func returnSkipsLaterReceive(ctx context.Context) error {
	c := make(chan error)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		c <- nil
		c <- nil
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		if err != nil {
			return err
		}
	}
	return <-c
}

func selectBeforeSpawn(ctx context.Context) error {
	c := make(chan error)
	select {
	case <-ctx.Done():
		return nil
	case <-c:
	}
	go func() { c <- nil }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c:
		return err
	}
}

func exitsInsteadOfReturning(ctx context.Context) error {
	c := make(chan error)
	go func() { c <- nil }()
	select {
	case <-ctx.Done():
		log.Fatal("cancelled")
	case err := <-c:
		return err
	}
	return nil
}

func fixedCountReceives() int {
	c := make(chan int)
	for i := range 2 {
		go func() { c <- i }()
	}
	return <-c + <-c
}

func fastPathReturns(ctx context.Context, fast bool) int {
	c := make(chan int)
	if fast {
		go func() { c <- 1 }()
		return <-c
	}
	go func() { c <- 2 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case v := <-c:
		return v
	case <-ctx.Done():
		return 0
	}
}

func firstPositive(xs []int) int {
	c := make(chan int)
	for _, x := range xs {
		if x > 0 {
			go func() { c <- x }()
			break
		}
	}
	return <-c
}

func firstPositivePerGroup(groups [][]int) int {
	c := make(chan int)
	for _, xs := range groups {
		for _, x := range xs {
			go func() { c <- x }() // MATCH /goroutines started in a loop send on unbuffered channel c, but c is received only once; every sender but the one received from blocks forever/
			break
		}
	}
	return <-c
}

func otherSenderSignals(bad bool) error {
	c := make(chan int)
	errc := make(chan error)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the err := <-errc case; give c a buffer of 2 or select on cancellation in the sender/
	go func() {            // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the err := <-errc case; give c a buffer of 2 or select on cancellation in the sender/
		if bad {
			errc <- errors.New("bad")
			return
		}
		c <- 2
	}()
	select {
	case <-c:
		return nil
	case err := <-errc:
		return err
	}
}

func parenthesizedSend(ctx context.Context) int {
	c := make(chan int)
	go func() { (c) <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case v := <-c:
		return v
	case <-ctx.Done():
		return 0
	}
}

func laterSelectDrains(sig chan int) error {
	c := make(chan error)
	go func() { c <- errors.New("x") }()
	select {
	case err := <-c:
		return err
	case <-sig:
	}
	select {
	case err := <-c:
		return err
	}
}

func laterSelectReturns(ctx context.Context, tick chan int) {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case <-tick:
	case <-c:
	}
	select {
	case <-ctx.Done():
		return
	case <-c:
	}
	<-c
}

func senderInOtherBranch(ctx context.Context, fast bool) int {
	c := make(chan int)
	if fast {
		go func() { c <- 1 }()
	} else {
		go func() { c <- 2 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		select {
		case v := <-c:
			return v
		case <-ctx.Done():
			return 0
		}
	}
	return <-c
}

func senderInOtherCase(ctx context.Context, mode int) int {
	c := make(chan int)
	switch mode {
	case 0:
		go func() { c <- 1 }()
	default:
		go func() { c <- 2 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		select {
		case v := <-c:
			return v
		case <-ctx.Done():
			return 0
		}
	}
	return <-c
}

func breakLeavesOnlySwitch(xs []int) int {
	c := make(chan int)
	for _, x := range xs {
		switch {
		case x > 0:
			if x > 1 {
				go func() { c <- x }() // MATCH /goroutines started in a loop send on unbuffered channel c, but c is received only once; every sender but the one received from blocks forever/
				break
			}
		}
	}
	return <-c
}

func breakAfterSwitchLeavesLoop(xs []int) int {
	c := make(chan int)
	for _, x := range xs {
		switch {
		case x > 0:
			go func() { c <- x }()
		}
		break
	}
	return <-c
}

func clauseParsesFlags(ctx context.Context) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case v := <-c:
		return v
	case <-ctx.Done():
		flag.Parse()
	}
	return 0
}

func gotoRetriesSelect() int {
	c := make(chan int)
	go func() { c <- 1 }()
	for {
	again:
		select {
		case <-time.After(time.Second):
			goto again
		case v := <-c:
			return v
		}
	}
}

func gotoLeavesLoop() int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-time.After(time.Second) case; make c buffered or select on cancellation in the sender/
	for {
		select {
		case <-time.After(time.Second):
			goto done
		case v := <-c:
			return v
		}
	}
done:
	return 0
}

func aliasedFatal(ctx context.Context) int {
	c := make(chan int)
	go func() { c <- 1 }()
	select {
	case <-ctx.Done():
		stdlog.Fatal("canceled")
	case v := <-c:
		return v
	}
	return 0
}

func innerLoopThenBreakOuter(rows [][]int) int {
	c := make(chan int)
outer:
	for _, row := range rows {
		for _, x := range row {
			go func() { c <- x }() // MATCH /goroutines started in a loop send on unbuffered channel c, but c is received only once; every sender but the one received from blocks forever/
		}
		break outer
	}
	return <-c
}

func innerBreakThenOuterBreak(rows [][]int) int {
	c := make(chan int)
	for _, row := range rows {
		for _, x := range row {
			go func() { c <- x }()
			break
		}
		break
	}
	return <-c
}

func closesDoneAfterSend(ctx context.Context) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() {
		c <- 1
		close(done)
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

func waitGroupClosesDone(xs []int) []int {
	results := make(chan int)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for _, x := range xs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- x
		}()
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	var out []int
	for {
		select {
		case r := <-results:
			out = append(out, r)
		case <-done:
			return out
		}
	}
}

func waitGroupSendsDone(work func() error) error {
	errCh := make(chan error)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := work(); err != nil {
				errCh <- err
			}
		}()
	}
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel done once the select takes the err := <-errCh case; make done buffered or select on cancellation in the sender/
		wg.Wait()
		done <- struct{}{}
	}()
	select {
	case err := <-errCh:
		return err
	case <-done:
		return nil
	}
}

func closedInDeferredLiteral(ctx context.Context) []byte {
	c := make(chan []byte)
	done := make(chan struct{})
	go func() {
		defer func() { close(done) }()
		b, err := work(ctx)
		if err != nil {
			return
		}
		c <- b
	}()
	select {
	case <-done:
		return nil
	case b := <-c:
		return b
	}
}

func loopSendersFirstError(ctx context.Context, n int) ([][]byte, error) {
	values := make(chan []byte)
	errs := make(chan error)
	for range n {
		go func() { // MATCH /goroutine can block forever sending on unbuffered channel values once the select takes the err := <-errs case; give values a buffer with room for every goroutine the loop starts or select on cancellation in the sender/
			b, err := work(ctx)
			if err != nil {
				errs <- err
				return
			}
			values <- b
		}()
	}
	var out [][]byte
	for range n {
		select {
		case b := <-values:
			out = append(out, b)
		case err := <-errs:
			return nil, err
		}
	}
	return out, nil
}

func senderAndSelectPerIteration(ctx context.Context, n int) error {
	values := make(chan []byte)
	errs := make(chan error)
	for range n {
		go func() {
			b, err := work(ctx)
			if err != nil {
				errs <- err
				return
			}
			values <- b
		}()
		select {
		case <-values:
		case err := <-errs:
			return err
		}
	}
	return nil
}

func sendAsSelectCase() error {
	c := make(chan int)
	errs := make(chan error)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the err := <-errs case; make c buffered or select on cancellation in the sender/
		select {
		case errs <- nil:
		}
		c <- 1
	}()
	select {
	case <-c:
		return nil
	case err := <-errs:
		return err
	}
}

func gotoLeavesSpawnLoop(xs []int) int {
	c := make(chan int)
	for _, x := range xs {
		go func() { c <- x }()
		goto done
	}
done:
	return <-c
}

func gotoRestartsSpawnLoop(xs []int) int {
	c := make(chan int)
	n := 0
again:
	n++
	for _, x := range xs {
		go func() { c <- x }() // MATCH /goroutines started in a loop send on unbuffered channel c, but c is received only once; every sender but the one received from blocks forever/
		if n < 2 {
			goto again
		}
		break
	}
	return <-c
}

type quietLogger struct{}

func (quietLogger) Fatal(...any) {}

func localShadowsLog(ctx context.Context) int {
	log := quietLogger{}
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case <-ctx.Done():
		log.Fatal("canceled")
	case v := <-c:
		return v
	}
	return 0
}

func nextValue() (int, error) { return 0, nil }

func producerSendsErrorLast(ctx context.Context) error {
	vals := make(chan int)
	errc := make(chan error)
	go func() {
		for {
			v, err := nextValue()
			if err != nil {
				errc <- err
				return
			}
			vals <- v
		}
	}()
	for {
		select {
		case err := <-errc:
			return err
		case v := <-vals:
			_ = v
		}
	}
}

func twoSendersOneSignal() (int, error) {
	vals := make(chan int)
	errc := make(chan error)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel vals once the select takes the err := <-errc case; give vals a buffer of 2 or select on cancellation in the sender/
		v, err := nextValue()
		if err != nil {
			errc <- err
			return
		}
		vals <- v
	}()
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel vals once the select takes the err := <-errc case; give vals a buffer of 2 or select on cancellation in the sender/
		v, err := nextValue()
		if err != nil {
			errc <- err
			return
		}
		vals <- v
	}()
	select {
	case err := <-errc:
		return 0, err
	case v := <-vals:
		return v, nil
	}
}

func guardedErrorThenReturn(ctx context.Context) (int, error) {
	vals := make(chan int)
	errc := make(chan error)
	go func() {
		v, err := nextValue()
		if err != nil {
			select {
			case errc <- err:
			case <-ctx.Done():
			}
			return
		}
		vals <- v
	}()
	select {
	case err := <-errc:
		return 0, err
	case v := <-vals:
		return v, nil
	}
}

type worker struct{}

func (*worker) run(c chan int) { c <- 1 }

func methodOnConstructedReceiver(ctx context.Context) int {
	w := &worker{}
	c := make(chan int)
	go w.run(c) // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case v := <-c:
		return v
	case <-ctx.Done():
		return 0
	}
}

func senderAfterSelectInLoop(ctx context.Context) {
	c := make(chan int)
	for i := range 3 {
		if i > 0 {
			select {
			case <-ctx.Done():
				return
			case <-c:
			}
		}
		go func() { c <- i }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; give c a buffer with room for every goroutine the loop starts or select on cancellation in the sender/
	}
}

func errorSentBeforeCleanup() (int, error) {
	vals := make(chan int)
	errc := make(chan error)
	go func() {
		v, err := nextValue()
		if err != nil {
			errc <- err
			log.Println(err)
			return
		}
		vals <- v
	}()
	select {
	case err := <-errc:
		return 0, err
	case v := <-vals:
		return v, nil
	}
}

func exitsInBranches(ctx context.Context, verbose bool) error {
	c := make(chan error)
	go func() { c <- nil }()
	select {
	case <-ctx.Done():
		if verbose {
			log.Fatal("cancelled")
		} else {
			stdlog.Fatalf("cancelled")
		}
	case err := <-c:
		return err
	}
	return nil
}

func exitsAfterSelect(ctx context.Context) error {
	c := make(chan error)
	go func() { c <- nil }()
	select {
	case <-ctx.Done():
	case err := <-c:
		return err
	}
	log.Fatal("cancelled")
	return nil
}

func loopsBackThroughSelectWithoutDefault(tick, a, b <-chan int) int {
	c := make(chan int)
	go func() { c <- 1 }()
	for {
		select {
		case <-tick:
		case r := <-c:
			return r
		}
		select {
		case <-a:
		case <-b:
		}
	}
}

func closesOnFailure(bad bool) int {
	res := make(chan int)
	failed := make(chan struct{})
	go func() {
		if bad {
			close(failed)
			return
		}
		res <- 1
	}()
	select {
	case v := <-res:
		return v
	case <-failed:
		return -1
	}
}

func closesThenSends(bad bool) int {
	res := make(chan int)
	failed := make(chan struct{})
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel res once the select takes the <-failed case; make res buffered or select on cancellation in the sender/
		if bad {
			close(failed)
		}
		res <- 1
	}()
	select {
	case v := <-res:
		return v
	case <-failed:
		return -1
	}
}

func senderSendsInLoop(ctx context.Context) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	go func() {            // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		for i := range 3 {
			c <- i
		}
	}()
	select {
	case <-ctx.Done():
		return 0
	case v := <-c:
		return v
	}
}

func receivedBeforeSecondSender(ctx context.Context) int {
	c := make(chan int)
	go func() { c <- 1 }()
	first := <-c
	go func() { c <- 2 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case v := <-c:
		return first + v
	case <-ctx.Done():
		return 0
	}
}

func genericSend[T any](c chan T, v T) { c <- v }

func explicitTypeArguments(ctx context.Context) int {
	c := make(chan int)
	go genericSend[int](c, 1) // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case v := <-c:
		return v
	case <-ctx.Done():
		return 0
	}
}

func receivedBeforeSenderSendsTwice(ctx context.Context) int {
	c := make(chan int)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		c <- 0
		c <- 1
	}()
	<-c
	select {
	case <-ctx.Done():
		return 0
	case v := <-c:
		return v
	}
}

func multiValueMake(ctx context.Context) int {
	a, b := make(chan int), make(chan int, 1)
	go func() { a <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel a once the select takes the <-ctx.Done() case; make a buffered or select on cancellation in the sender/
	b <- 2
	select {
	case <-ctx.Done():
		return <-b
	case v := <-a:
		return v
	}
}

func multiValueVar(ctx context.Context) int {
	var a, b = make(chan int), 0
	go func() { a <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel a once the select takes the <-ctx.Done() case; make a buffered or select on cancellation in the sender/
	select {
	case <-ctx.Done():
		return b
	case v := <-a:
		return v
	}
}

// One send on each branch is one send: the value received before the select was the only one.
func branchSendReceivedBefore(ctx context.Context, cond bool) int {
	c := make(chan int)
	go func() {
		if cond {
			c <- 1
		} else {
			c <- 2
		}
	}()
	v := <-c
	select {
	case <-ctx.Done():
		return v
	case w := <-c:
		return v + w
	}
}

func sendThree(c chan int) {
	for i := range 3 {
		c <- i
	}
}

func namedLoopSenderReceivedBefore(ctx context.Context) int {
	c := make(chan int)
	go sendThree(c) // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	v := <-c
	select {
	case <-ctx.Done():
		return v
	case w := <-c:
		return v + w
	}
}

func sendOne(c chan int) { c <- 1 }

func namedOnceSenderReceivedBefore(ctx context.Context) int {
	c := make(chan int)
	go sendOne(c)
	v := <-c
	select {
	case <-ctx.Done():
		return v
	case w := <-c:
		return v + w
	}
}

// Each group gets a new channel, received once, so all but one sender of each group block.
func freshChannelPerGroup(groups [][]int) int {
	sum := 0
	for _, g := range groups {
		c := make(chan int)
		for _, x := range g {
			go func() { c <- x }() // MATCH /goroutines started in a loop send on unbuffered channel c, but c is received only once; every sender but the one received from blocks forever/
		}
		sum += <-c
	}
	return sum
}

func freshChannelPerItem(xs []int) int {
	sum := 0
	for _, x := range xs {
		c := make(chan int)
		go func() { c <- x }()
		sum += <-c
	}
	return sum
}

// The cancellation case sets the loop condition, so the loop ends without receiving.
func loopEndedByCancel(ctx context.Context) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	done, v := false, 0
	for !done {
		select {
		case v = <-c:
			done = true
		case <-ctx.Done():
			done = true
		}
	}
	return v
}

func loopEndedByReceive(tick <-chan time.Time) int {
	c := make(chan int)
	go func() { c <- 1 }()
	done, v := false, 0
	for !done {
		select {
		case v = <-c:
			done = true
		case <-tick:
		}
	}
	return v
}

func sendCountdown(c chan int, n int) {
	if n > 0 {
		c <- n
		sendCountdown(c, n-1)
	}
}

func recursiveSenderReceivedBefore(ctx context.Context) int {
	c := make(chan int)
	go sendCountdown(c, 3) // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	v := <-c
	select {
	case <-ctx.Done():
		return v
	case w := <-c:
		return v + w
	}
}

func sendAtBottom(c chan int, n int) {
	if n > 0 {
		sendAtBottom(c, n-1)
	} else {
		c <- n
	}
}

func recursiveOnceSenderReceivedBefore(ctx context.Context) int {
	c := make(chan int)
	go sendAtBottom(c, 3)
	v := <-c
	select {
	case <-ctx.Done():
		return v
	case w := <-c:
		return v + w
	}
}

func inc(n *int) { *n++ }

// The timeout case sets the loop condition through a pointer, so the loop ends without receiving.
func loopEndedThroughPointer(tick <-chan time.Time) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-tick case; make c buffered or select on cancellation in the sender/
	tries := 0
	for tries < 3 {
		select {
		case v := <-c:
			return v
		case <-tick:
			inc(&tries)
		}
	}
	return 0
}

// The first sender sends once on every path, as its error branch returns, so v takes its value.
func earlyReturnSenderReceivedBefore(ctx context.Context) int {
	c := make(chan int)
	go func() {
		b, err := work(ctx)
		if err != nil {
			c <- -1
			return
		}
		c <- len(b)
	}()
	v := <-c
	go func() { c <- 2 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case w := <-c:
		return v + w
	case <-ctx.Done():
		return v
	}
}

// A parenthesized receive from the signal channel is still the sender's signal.
func parenthesizedSignal() int {
	done := make(chan struct{})
	c := make(chan int)
	go func() {
		defer close(done)
		c <- 1
	}()
	select {
	case <-(done):
		return 0
	case v := <-c:
		return v
	}
}

// The local close is not the builtin, so a receive from done says nothing about the sender.
func shadowedClose() int {
	close := func(chan struct{}) {}
	done := make(chan struct{})
	c := make(chan int)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-done case; make c buffered or select on cancellation in the sender/
		defer close(done)
		c <- 1
	}()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

// The second sender starts after the first select and is left behind when the second select is cancelled.
func senderBeforeSecondSelect(ctx context.Context) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case <-ctx.Done():
		return 0
	case v := <-c:
		_ = v
	}
	go func() { c <- 2 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; give c a buffer of 2 or select on cancellation in the sender/
	select {
	case <-ctx.Done():
		return 0
	case v := <-c:
		return v
	}
}

type loopState struct {
	done  bool
	polls int
}

// The cancellation clause sets the field the loop condition reads; setting another field keeps the loop going.
func loopEndedByField(ctx context.Context, tick <-chan time.Time) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	var s loopState
	for !s.done {
		select {
		case v := <-c:
			return v
		case <-tick:
			s.polls++
		case <-ctx.Done():
			s.done = true
		}
	}
	return 0
}

func running(s loopState) bool { return !s.done }

func (s *loopState) running() bool { return !s.done }

// The condition reads all of s, so setting one of its fields can end the loop.
func loopEndedByFieldOfArgument(tick <-chan time.Time) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-tick case; make c buffered or select on cancellation in the sender/
	var s loopState
	for running(s) {
		select {
		case v := <-c:
			return v
		case <-tick:
			s.done = true
		}
	}
	return 0
}

// The method may read every field of its receiver, so setting one can end the loop.
func loopEndedByFieldOfReceiver(tick <-chan time.Time) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-tick case; make c buffered or select on cancellation in the sender/
	s := &loopState{}
	for s.running() {
		select {
		case v := <-c:
			return v
		case <-tick:
			s.polls++
		}
	}
	return 0
}

func loopSendersBeforeSelect(ctx context.Context, urls []string) int {
	c := make(chan int)
	for range urls {
		go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; give c a buffer with room for every goroutine the loop starts or select on cancellation in the sender/
	}
	select {
	case v := <-c:
		return v
	case <-ctx.Done():
		return 0
	}
}

func senderFallsThrough(ctx context.Context, x int) {
	c := make(chan int)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		switch x {
		case 1:
			c <- 1
			fallthrough
		case 2:
			c <- 2
		}
	}()
	<-c
	select {
	case <-c:
	case <-ctx.Done():
	}
}

// The case sets the variable the loop condition reads through a dereference, so the loop can end.
func loopEndedThroughDeref(tick <-chan time.Time, done *bool) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-tick case; make c buffered or select on cancellation in the sender/
	for !*done {
		select {
		case v := <-c:
			return v
		case <-tick:
			*done = true
		}
	}
	return 0
}

// The case sets the element the loop condition reads, so the loop can end.
func loopEndedThroughIndex(tick <-chan time.Time, flags []bool) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-tick case; make c buffered or select on cancellation in the sender/
	for !flags[0] {
		select {
		case v := <-c:
			return v
		case <-tick:
			flags[0] = true
		}
	}
	return 0
}

// The case changes the index the loop condition reads, not an element: the loop can still end.
func loopEndedThroughIndexVariable(tick <-chan time.Time, flags []bool) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-tick case; make c buffered or select on cancellation in the sender/
	i := 0
	for !flags[i] {
		select {
		case v := <-c:
			return v
		case <-tick:
			i++
		}
	}
	return 0
}

// Known gap: only exits from the standard library count. The process exits in both cases below, yet each is
// reported, as an untyped rule cannot tell logger.Fatalf from t.Fatal and does not follow die into log.Fatal.
func knownGapThirdPartyFatal(ctx context.Context, logger interface{ Fatalf(string, ...any) }) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case <-ctx.Done():
		logger.Fatalf("canceled")
		return 0
	case v := <-c:
		return v
	}
}

func die(msg string) { log.Fatal(msg) }

func knownGapExitHelper(ctx context.Context) int {
	c := make(chan int)
	go func() { c <- 1 }() // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
	select {
	case <-ctx.Done():
		die("canceled")
		return 0
	case v := <-c:
		return v
	}
}

// Known gap: the select takes one value from the goroutines the loop starts, and the rest block forever,
// but loop senders are counted only when no select receives from the channel.
func knownGapLoopSendersSelect(tick <-chan time.Time, urls []string) string {
	c := make(chan string)
	for _, u := range urls {
		go func() { c <- u }()
	}
	for {
		select {
		case <-tick:
		case v := <-c:
			return v
		}
	}
}

// Known gap: a send that is a case of a select with another case counts as safe, even when every case
// sends on the abandoned channel.
func knownGapGuardedSendOnlyOnChannel(ctx context.Context) int {
	c := make(chan int)
	go func() {
		select {
		case c <- 1:
		case c <- 2:
		}
	}()
	select {
	case <-ctx.Done():
		return 0
	case v := <-c:
		return v
	}
}

// Known gap: any argument-less Wait before close(done) counts as waiting for the senders, so the done case
// is trusted though cmd.Wait does not wait for the goroutine sending on c.
func knownGapUnrelatedWait(cmd interface{ Wait() error }) int {
	c := make(chan int)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cmd.Wait()
	}()
	go func() { c <- 1 }()
	select {
	case <-done:
		return 0
	case v := <-c:
		return v
	}
}

// Known gap: calls are not followed, so stop ending the loop is missed and the sender blocks forever
// once the loop ends.
func knownGapClosureEndsLoop(tick <-chan time.Time) int {
	c := make(chan int)
	go func() { c <- 1 }()
	done := false
	stop := func() { done = true }
	for !done {
		select {
		case v := <-c:
			return v
		case <-tick:
			stop()
		}
	}
	return 0
}

// Known gap: one report per goroutine. The sender leaks on a through the first select and on b through
// the second, but only a is named.
func knownGapSenderLeaksOnTwoChannels(ctx context.Context) int {
	a, b := make(chan int), make(chan int)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel a once the select takes the <-ctx.Done() case; make a buffered or select on cancellation in the sender/
		a <- 1
		b <- 2
	}()
	select {
	case <-ctx.Done():
		return 0
	case <-a:
	}
	select {
	case <-ctx.Done():
		return 0
	case v := <-b:
		return v
	}
}

// An earlier clause that reaches a later receive does not hide a later clause that returns without one.
func laterClauseAbandons(ctx context.Context, d time.Duration) int {
	c := make(chan int)
	go func() { // MATCH /goroutine can block forever sending on unbuffered channel c once the select takes the <-ctx.Done() case; make c buffered or select on cancellation in the sender/
		c <- 1
	}()
	select {
	case v := <-c:
		return v
	case <-time.After(d):
	case <-ctx.Done():
		return 0
	}
	return <-c
}

// A sender whose one send is in a deferred closure sends once: the receive before the select took its value.
func deferredSendReceivedBefore(ctx context.Context) int {
	c := make(chan int)
	go func() {
		defer func() { c <- 1 }()
		work(ctx)
	}()
	v := <-c
	select {
	case w := <-c:
		return v + w
	case <-ctx.Done():
		return v
	}
}
