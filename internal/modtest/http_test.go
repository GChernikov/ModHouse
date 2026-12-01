package modtest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHTTPRequiresFinalEndpoint(t *testing.T) {
	var finalCalls atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/result" {
			finalCalls.Add(1)
			w.WriteHeader(http.StatusOK)

			return
		}
		http.Redirect(w, r, "/result", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(endpoint.Close)
	client := &HTTP{URL: endpoint.URL}
	_, err := client.text(t.Context(), "sandbox", "SELECT 1")
	if err == nil || !strings.Contains(err.Error(), "Configure its final URL") {
		t.Fatalf("expected an endpoint diagnostic, got %v", err)
	}
	if got := finalCalls.Load(); got != 0 {
		t.Errorf("followed a redirect, got %d calls at the second endpoint", got)
	}
}
