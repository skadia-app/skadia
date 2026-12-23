package auth

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

type refusingTransport struct{ requested string }

func (r *refusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requested = req.URL.Path
	return nil, errors.New("connection refused")
}

// Callers log the error, so it must not repeat the address of the request.
func TestCheckHIBPErrorDoesNotNameTheAddress(t *testing.T) {
	transport := &refusingTransport{}
	previous := hibpClient
	hibpClient = &http.Client{Transport: transport}
	t.Cleanup(func() { hibpClient = previous })

	_, err := CheckHIBP("correct horse battery staple")
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("error = %v, want the reason of the failure", err)
	}
	if transport.requested == "" || strings.Contains(err.Error(), transport.requested) {
		t.Errorf("error repeats the address %q: %v", transport.requested, err)
	}
}
