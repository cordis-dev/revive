package fixtures

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeTransport struct{}

func (fakeTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, nil }

func BenchmarkRoundTrip(b *testing.B) {
	var rt http.RoundTripper = fakeTransport{}
	req := httptest.NewRequest(http.MethodPost, "http://example.com/", strings.NewReader("payload"))
	for b.Loop() {
		_, _ = rt.RoundTrip(req)
	}
}
