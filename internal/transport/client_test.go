package transport

import (
	"net/http"
	"testing"
	"time"
)

type stubRoundTripper struct{}

func (stubRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, nil
}

func TestNewPreservesDefaultOrInjectedProxyPolicy(t *testing.T) {
	created := New("https://example.test/api/v1", time.Second, time.Second, nil)
	createdTransport, ok := created.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("created transport = %T, want *http.Transport", created.httpClient.Transport)
	}
	if createdTransport.Proxy == nil {
		t.Fatal("created transport lost Go's default environment proxy resolver")
	}

	injectedTransport := &http.Transport{Proxy: nil}
	injected := &http.Client{Transport: injectedTransport}
	configured := New("https://example.test/api/v1", time.Second, time.Second, injected)
	if configured.httpClient != injected {
		t.Fatal("New mutated or replaced the injected HTTP client")
	}
	if configured.httpClient.Transport != injectedTransport {
		t.Fatal("New changed the injected proxy/transport policy")
	}

	originalDefault := http.DefaultTransport
	http.DefaultTransport = stubRoundTripper{}
	t.Cleanup(func() { http.DefaultTransport = originalDefault })
	fallback := New("https://example.test/api/v1", time.Second, time.Second, nil)
	fallbackTransport, ok := fallback.httpClient.Transport.(*http.Transport)
	if !ok || fallbackTransport.Proxy == nil {
		t.Fatal("fallback transport did not restore Go's default proxy resolver")
	}
}
