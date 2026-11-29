package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestCheckServerHealth(t *testing.T) {
	for _, test := range []struct {
		name      string
		status    int
		body      string
		wantError bool
	}{
		{"ready", http.StatusOK, `{"status":"ok"}`, false},
		{"unavailable", http.StatusServiceUnavailable, `{"status":"ok"}`, true},
		{"other application", http.StatusOK, `<html>Welcome</html>`, true},
		{"unhealthy", http.StatusOK, `{"status":"starting"}`, true},
		{"oversized response", http.StatusOK, strings.Repeat(" ", 1025) + `{"status":"ok"}`, true},
		{"redirect", http.StatusFound, `{"status":"ok"}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/health" {
					t.Errorf("unexpected path: %s", r.URL.Path)
				}
				w.Header().Set("Location", "/health")
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			address, _ := url.Parse(server.URL)
			if err := checkServerHealth(address.Host, 0); (err != nil) != test.wantError {
				t.Fatalf("checkServerHealth() = %v; wantError=%v", err, test.wantError)
			}
		})
	}
}

func TestCheckServerHealthWildcardAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://127.0.0.1")
	for _, host := range []string{"", "0.0.0.0"} {
		if err := checkServerHealth(host+address, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkServerHealth("missing-port", 0); err == nil {
		t.Fatal("invalid address accepted")
	}
}
