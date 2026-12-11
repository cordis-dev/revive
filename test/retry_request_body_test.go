package test_test

import (
	"testing"

	"github.com/mgechev/revive/rule"
)

func TestRetryRequestBody(t *testing.T) {
	testRule(t, "retry_request_body", &rule.RetryRequestBodyRule{})
}

func TestRetryRequestBodySyntax(t *testing.T) {
	testRule(t, "retry_request_body_syntax", &rule.RetryRequestBodyRule{})
}

func TestRetryRequestBodyBenchmark(t *testing.T) {
	testRule(t, "retry_request_body_test", &rule.RetryRequestBodyRule{})
}
