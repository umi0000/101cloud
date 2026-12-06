package instances

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode"

	"101cloud/backend/internal/platform"
)

func TestNVIDIAReadinessProtocol(t *testing.T) {
	const unavailable = "nvidia_readiness_unavailable"
	for _, tc := range []struct {
		name       string
		status     int
		body, code string
	}{
		{"ready", 200, `{"status":"ready"}`, ""},
		{"mismatch", 200, `{"status":"driver_library_mismatch"}`, "nvidia_driver_library_mismatch"},
		{"probe timed out", 200, `{"status":"timeout"}`, "nvidia_readiness_timeout"},
		{"driver unavailable", 200, `{"status":"unavailable"}`, unavailable},
		{"old agent", 404, `{"error":"not_found"}`, unavailable},
		{"request failed", 503, `{"status":"ready"}`, unavailable},
		{"partial response", 206, `{"status":"ready"}`, unavailable},
		{"invalid JSON", 200, `{"status":"ready"`, unavailable},
		{"missing status", 200, `{}`, unavailable},
		{"non-string status", 200, `{"status":true}`, unavailable},
		{"unexpected status", 200, `{"status":"/host/private/nvml-log"}`, unavailable},
		{"extra field", 200, `{"status":"ready","log":"/host/private/nvml-log"}`, unavailable},
		{"duplicate status", 200, `{"status":"unavailable","status":"ready"}`, unavailable},
		{"trailing value", 200, `{"status":"ready"}{}`, unavailable},
		{"oversized body", 200, `{"status":"ready"}` + strings.Repeat(" ", 256), unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.RequestURI != "/agent/v1/nvidia/readiness" || r.ContentLength != 0 {
					t.Errorf("unexpected readiness request: %s %s length=%d", r.Method, r.RequestURI, r.ContentLength)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			assertNVIDIAReadinessError(t, checkNVIDIAReadiness(ctx, server.Client(), server.URL), tc.code)
		})
	}
}

func TestNVIDIAReadinessRejectsTruncatedHTTPResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "128")
		_, _ = io.WriteString(w, `{"status":"ready"}`)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	assertNVIDIAReadinessError(t, checkNVIDIAReadiness(ctx, server.Client(), server.URL), "nvidia_readiness_unavailable")
}

func TestNVIDIAReadinessDeadlineDuringResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Send valid-looking JSON, but do not finish the response; the worker
		// must reject a success prefix in a stalled response body.
		_, _ = io.WriteString(w, `{"status":"ready"}`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	assertNVIDIAReadinessError(t, checkNVIDIAReadiness(ctx, server.Client(), server.URL), "nvidia_readiness_timeout")
}

func assertNVIDIAReadinessError(t *testing.T, err error, code string) {
	t.Helper()
	if code == "" {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	var typed *platform.HTTPError
	if !errors.As(err, &typed) || typed.Status != http.StatusServiceUnavailable || typed.Code != code {
		t.Fatalf("readiness error = %v, want typed 503 %s", err, code)
	}
	if typed.Details != nil || strings.Contains(typed.Message, "/host/private/") || !strings.ContainsFunc(typed.Message, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		t.Fatalf("unsafe or untranslated readiness error: %+v", typed)
	}
}
