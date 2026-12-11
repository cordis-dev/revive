package fixtures

import (
	"net/http"

	"github.com/hashicorp/go-retryablehttp"
	"k8s.io/client-go/rest"
)

// Cases retry-request-body settles from the syntax: these imports are not resolved, so their types are missing.

type wrapper struct {
	next   http.RoundTripper
	config *rest.Config
}

func (w *wrapper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := w.next.RoundTrip(req)
	for i := 0; err != nil && i < w.config.Burst; i++ {
		resp, err = w.next.RoundTrip(req) // MATCH /w.next.RoundTrip sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
	}
	return resp, err
}

func retryDeclaredClient(req *http.Request, config *rest.Config) (*http.Response, error) {
	var client *http.Client = rest.HTTPClientFor(config)
	resp, err := client.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		resp, err = client.Do(req) // MATCH /client.Do sends req again, but an earlier send read its body to the end: take a fresh body from req.GetBody before the retry, or retry only requests without a body/
	}
	return resp, err
}

// The type of req is missing: the rule stays silent.
func retryUnknownRequest(c *http.Client, url string) (*http.Response, error) {
	req := retryablehttp.FromRequest(url)
	resp, err := c.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		resp, err = c.Do(req)
	}
	return resp, err
}

// The type of c is missing: the rule stays silent.
func retryUnknownClient(c *rest.Interface, req *http.Request) (*http.Response, error) {
	resp, err := c.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		resp, err = c.Do(req)
	}
	return resp, err
}

// A retryablehttp request rewinds its body on each attempt.
func retryRetryable(c *retryablehttp.Client, req *retryablehttp.Request) (*http.Response, error) {
	resp, err := c.Do(req)
	for i := 0; err != nil && i < 3; i++ {
		resp, err = c.Do(req)
	}
	return resp, err
}
