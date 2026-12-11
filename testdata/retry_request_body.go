package fixtures

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"strings"
	"time"
)

// The shape of roundTrip in helm's pkg/kubeenv/roundtripper.go: on some server errors it calls itself again with
// the same request.
type retryingRoundTripper struct {
	wrapped http.RoundTripper
}

func (rt *retryingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return rt.roundTrip(req, 1, nil)
}

func (rt *retryingRoundTripper) roundTrip(req *http.Request, retry int, prevResp *http.Response) (*http.Response, error) {
	if retry < 0 {
		return prevResp, nil
	}
	resp, err := rt.wrapped.RoundTrip(req)
	if err != nil || resp.StatusCode < 500 {
		return resp, err
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return resp, err
	}
	r := bytes.NewReader(b)
	r.Seek(0, io.SeekStart) // rewinds the response, not the request
	resp.Body = io.NopCloser(r)
	if strings.HasSuffix(string(b), "etcdserver: leader changed") {
		return rt.roundTrip(req, retry-1, resp) // MATCH /rt.roundTrip sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
	}
	return resp, nil
}

// The shape of RoundTrip in argo-cd's util/kube/failureretrywrapper.go: a loop sends the same request again.
type failureRetryRoundTripper struct {
	roundTripper      http.RoundTripper
	failureRetryCount int
}

func shouldRetry(counter int, _ *http.Request, response *http.Response, err error) bool {
	return counter > 0 && (err != nil || response.StatusCode == http.StatusServiceUnavailable)
}

func (frt *failureRetryRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := frt.roundTripper.RoundTrip(r)
	counter := frt.failureRetryCount
	for shouldRetry(counter, r, resp, err) {
		println("retrying", r.URL.Path, r.Method)
		time.Sleep(time.Second)
		resp, err = frt.roundTripper.RoundTrip(r) // MATCH /frt.roundTripper.RoundTrip sends r again, but an earlier send read its body to the end: take a fresh body from r.GetBody before the retry, or retry only requests without a body/
		counter--
	}
	return resp, err
}

func doWithRetries(c *http.Client, url string, payload []byte) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		resp, err := c.Do(req) // MATCH /c.Do sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
		if err == nil || attempt == 3 {
			return resp, err
		}
	}
}

func defaultClientRetry(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultClient.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		resp, err = http.DefaultClient.Do(req) // MATCH /http.DefaultClient.Do sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
	}
	return resp, err
}

type clientHolder struct {
	*http.Client
}

func (h clientHolder) post(ctx context.Context, url string, body io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, body)
	if err != nil {
		return err
	}
	for range 3 {
		resp, err := h.Do(req) // MATCH /h.Do sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
		if err == nil {
			return resp.Body.Close()
		}
	}
	return errors.New("gave up")
}

func retryInLiteral(rt http.RoundTripper) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		var resp *http.Response
		var err error
		for range 3 {
			if resp, err = rt.RoundTrip(req); err == nil { // MATCH /rt.RoundTrip sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
				break
			}
		}
		return resp, err
	}
}

// Retries that renew the body.

func retryGetBody(rt http.RoundTripper, req *http.Request) (*http.Response, error) {
	resp, err := rt.RoundTrip(req)
	for i := 0; i < 3 && err != nil; i++ {
		body, bodyErr := req.GetBody()
		if bodyErr != nil {
			return nil, bodyErr
		}
		retry := req.Clone(req.Context())
		retry.Body = body
		resp, err = rt.RoundTrip(retry)
	}
	return resp, err
}

func retrySetBody(c *http.Client, url string, payload []byte) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return nil, err
	}
	for {
		req.Body = io.NopCloser(bytes.NewReader(payload))
		resp, err := c.Do(req)
		if err == nil {
			return resp, nil
		}
	}
}

func retrySeek(c *http.Client, url string, payload []byte) (*http.Response, error) {
	body := bytes.NewReader(payload)
	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}
	for {
		if _, err := body.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		resp, err := c.Do(req)
		if err == nil {
			return resp, nil
		}
	}
}

func retryNewRequest(c *http.Client, url string, payload []byte) (*http.Response, error) {
	for {
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		resp, err := c.Do(req)
		if err == nil {
			return resp, nil
		}
	}
}

func retryClone(ctx context.Context, rt http.RoundTripper, req *http.Request) (*http.Response, error) {
	resp, err := rt.RoundTrip(req)
	for err != nil {
		req = newAttempt(ctx, req)
		resp, err = rt.RoundTrip(req)
	}
	return resp, err
}

func newAttempt(ctx context.Context, req *http.Request) *http.Request {
	clone := req.Clone(ctx)
	if req.GetBody != nil {
		clone.Body, _ = req.GetBody()
	}
	return clone
}

func retryWithTimeout(c *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := c.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		req = req.WithContext(ctx) // the copy shares the body the first send read
		resp, err = c.Do(req)      // MATCH /c.Do sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
		cancel()
	}
	return resp, err
}

func retryEach(c *http.Client, reqs []*http.Request) {
	for _, req := range reqs {
		resp, err := c.Do(req)
		if err == nil {
			resp.Body.Close()
		}
	}
}

// Requests with no body.

type apiClient struct {
	c *http.Client
}

func (a *apiClient) newRequest(method, url string, body io.Reader) (*http.Request, error) {
	return http.NewRequest(method, url, body)
}

func (a *apiClient) poll(url string) (*http.Response, error) {
	req, err := a.newRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	for {
		resp, err := a.c.Do(req)
		if err == nil {
			return resp, nil
		}
	}
}

func (a *apiClient) retryPost(url string, body io.Reader) (*http.Response, error) {
	req, err := a.newRequest(http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}
	for {
		resp, err := a.c.Do(req) // MATCH /a.c.Do sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
		if err == nil {
			return resp, nil
		}
	}
}

func retryGet(c *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	for {
		resp, err := c.Do(req)
		if err == nil {
			return resp, nil
		}
	}
}

func retryNoBody(ctx context.Context, c *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		resp, err = c.Do(req)
	}
	return resp, err
}

func retryHead(c *http.Client, url string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodHead, url, body)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		resp, err = c.Do(req)
	}
	return resp, err
}

func retryDeclaredGet(c *http.Client, url string, body io.Reader) (*http.Response, error) {
	var req *http.Request
	var err error
	if body == nil {
		req, err = http.NewRequest(http.MethodGet, url, nil)
	} else {
		req, err = http.NewRequest(http.MethodPost, url, body)
	}
	if err != nil {
		return nil, err
	}
	for {
		resp, err := c.Do(req)
		if err == nil {
			return resp, nil
		}
	}
}

func retryDeclaredPost(c *http.Client, url string, body io.Reader) (*http.Response, error) {
	var req *http.Request
	var err error
	req, err = http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}
	for {
		resp, err := c.Do(req) // MATCH /c.Do sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
		if err == nil {
			return resp, nil
		}
	}
}

func retryLiteralRequest(c *http.Client, header http.Header) (*http.Response, error) {
	req := &http.Request{Method: http.MethodGet, Header: header}
	resp, err := c.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		resp, err = c.Do(req)
	}
	return resp, err
}

// Retries only of requests with no body.

func retryBodyCheck(rt http.RoundTripper, req *http.Request) (*http.Response, error) {
	resp, err := rt.RoundTrip(req)
	for err != nil && (req.Body == nil || req.Body == http.NoBody) {
		resp, err = rt.RoundTrip(req)
	}
	return resp, err
}

func retryMethodCheck(rt http.RoundTripper, req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return rt.RoundTrip(req)
	}
	resp, err := rt.RoundTrip(req)
	for range 3 {
		if err == nil {
			break
		}
		resp, err = rt.RoundTrip(req)
	}
	return resp, err
}

func retryHelperCheck(c *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := c.Do(req)
	for err != nil && idempotent(req) {
		resp, err = c.Do(req)
	}
	return resp, err
}

func idempotent(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

func retryAfterDump(c *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := c.Do(req)
	for err != nil {
		_, _ = httputil.DumpRequestOut(req, true)
		resp, err = c.Do(req)
	}
	return resp, err
}

// Sends that are not retries.

func sendTwoRequests(c *http.Client, first, second *http.Request) error {
	if _, err := c.Do(first); err != nil {
		return err
	}
	_, err := c.Do(second)
	return err
}

// The shape of tests that send a request twice to a fake transport, which never reads the body.
func sendTwiceInARow(rt http.RoundTripper, url string) error {
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader("payload"))
	if err != nil {
		return err
	}
	if _, err := rt.RoundTrip(req); err != nil {
		return err
	}
	_, err = rt.RoundTrip(req)
	return err
}

func sendOnceInLoop(rt http.RoundTripper, req *http.Request) (*http.Response, error) {
	for {
		resp, err := rt.RoundTrip(req)
		return resp, err
	}
}

func sendOrFallBack(c *http.Client, req *http.Request) (*http.Response, error) {
	if c != nil {
		return c.Do(req)
	}
	return http.DefaultClient.Do(req)
}

type doer interface {
	Do(req *http.Request) (*http.Response, error)
}

func retryDoer(d doer, req *http.Request) (*http.Response, error) {
	resp, err := d.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		resp, err = d.Do(req)
	}
	return resp, err
}

func retryInGoroutineLiteral(rt http.RoundTripper, req *http.Request) {
	go func() {
		_, _ = rt.RoundTrip(req)
	}()
	_, _ = rt.RoundTrip(req)
}

func recurseWithOtherRequest(rt http.RoundTripper, req *http.Request, retry int) (*http.Response, error) {
	resp, err := rt.RoundTrip(req)
	if err != nil && retry > 0 {
		next := req.Clone(req.Context())
		return recurseWithOtherRequest(rt, next, retry-1)
	}
	return resp, err
}

// Retries that send a copy: the copy shares the body that the first send read.

func retryShadowingClone(ctx context.Context, c *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := c.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		req := req.Clone(ctx)
		resp, err = c.Do(req) // MATCH /c.Do sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
	}
	return resp, err
}

func retryCopyPerAttempt(ctx context.Context, rt http.RoundTripper, req *http.Request) (*http.Response, error) {
	for {
		r := req.WithContext(ctx)
		resp, err := rt.RoundTrip(r) // MATCH /rt.RoundTrip sends r again, but an earlier send read its body to the end: take a fresh body from r.GetBody before the retry, or retry only requests without a body/
		if err == nil {
			return resp, nil
		}
	}
}

func retryCopyWithBody(ctx context.Context, rt http.RoundTripper, req *http.Request, payload []byte) (*http.Response, error) {
	for {
		r := req.Clone(ctx)
		r.Body = io.NopCloser(bytes.NewReader(payload))
		resp, err := rt.RoundTrip(r)
		if err == nil {
			return resp, nil
		}
	}
}

// Retries that build the request again indirectly.

func retryRebuildInLiteral(c *http.Client, url string, payload []byte) (*http.Response, error) {
	var req *http.Request
	build := func() {
		req, _ = http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	}
	build()
	resp, err := c.Do(req)
	for err != nil {
		build()
		resp, err = c.Do(req)
	}
	return resp, err
}

func retryRebuildThroughPointer(c *http.Client, url string, payload []byte) (*http.Response, error) {
	var req *http.Request
	rebuild(&req, url, payload)
	resp, err := c.Do(req)
	for err != nil {
		rebuild(&req, url, payload)
		resp, err = c.Do(req)
	}
	return resp, err
}

func rebuild(req **http.Request, url string, payload []byte) {
	*req, _ = http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
}

// Retries that build the request again on every attempt after the first.

func retryRebuildAfterFirst(c *http.Client, url string, payload []byte) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	var resp *http.Response
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			req, err = http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
			if err != nil {
				return nil, err
			}
		}
		resp, err = c.Do(req)
		if err == nil {
			return resp, nil
		}
	}
	return resp, err
}

func retryRebuildAfterFirstRange(c *http.Client, url string, payload []byte) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	var resp *http.Response
	for attempt := range 3 {
		if attempt != 0 {
			req, _ = http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
		}
		resp, err = c.Do(req)
		if err == nil {
			return resp, nil
		}
	}
	return resp, err
}

func retryRebuildAfterFirstLoopOnly(c *http.Client, url string, payload []byte) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		if i > 0 {
			req, _ = http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
		}
		resp, err = c.Do(req) // MATCH /c.Do sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
	}
	return resp, err
}
