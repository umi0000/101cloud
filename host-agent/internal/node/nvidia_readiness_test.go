package node

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"101cloud/hostagent/internal/gateway"
)

func TestNVIDIAReadinessCommand(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for _, tc := range []struct {
		name, script, want string
	}{
		{"missing command", "", "unavailable"},
		{"ready", "printf '%s\\n' '" + firstUUID + "' '" + secondUUID + "'", "ready"},
		{"stdout mismatch", "echo 'Failed to initialize NVML: Driver/library version mismatch'; exit 255", "driver_library_mismatch"},
		{"stderr mismatch", "echo 'Failed to initialize NVML: Driver/library version mismatch' >&2; exit 255", "driver_library_mismatch"},
		{"missing driver", "echo 'NVIDIA driver is not loaded.' >&2; exit 9", "unavailable"},
		{"no GPUs", "echo 'No devices were found'", "unavailable"},
		{"empty success", ":", "unavailable"},
		{"partial query", "echo '" + firstUUID + "'; echo 'Unable to determine the device handle'", "unavailable"},
		{"valid stderr only", "echo '" + firstUUID + "' >&2", "unavailable"},
		{"too much output", "echo '" + firstUUID + "'; /usr/bin/head -c 1048576 /dev/zero", "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.script != "" {
				writeNVIDIASMITestScript(t, bin, tc.script)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if got := queryNVIDIAReadiness(ctx); got != tc.want {
				t.Fatalf("readiness = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNVIDIAReadinessCommandDeadline(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	writeNVIDIASMITestScript(t, bin, "echo '"+firstUUID+"'; while :; do :; done")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if got := queryNVIDIAReadiness(ctx); got != "timeout" {
		t.Fatalf("partially completed query at deadline reported %q", got)
	}
}

func TestNVIDIAReadinessAPI(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	writeNVIDIASMITestScript(t, bin, "echo 'Failed to initialize NVML: Driver/library version mismatch' >&2; echo '/host/private/nvml-log' >&2; exit 255")
	service, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	// Do not require actual NVIDIA devices to exercise the endpoint and the
	// failure path of the real command implementation.
	service.nvidiaProber = queryNVIDIAReadiness
	const path = "/agent/v1/nvidia/readiness"
	token := strings.Repeat("A", 43)
	handler := gateway.TokenAuth(token, service)
	for _, tc := range []struct {
		name, method, path, body, token string
		wantStatus                      int
	}{
		{"anonymous", http.MethodGet, path, "", "", 401},
		{"invalid token", http.MethodGet, path, "", strings.Repeat("B", 43), 401},
		{"wrong method", http.MethodPost, path, "", token, 405},
		{"query", http.MethodGet, path + "?gpu=private", "", token, 400},
		{"body", http.MethodGet, path, "private", token, 400},
		{"authorized", http.MethodGet, path, "", token, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			request.TLS = &tls.ConnectionState{}
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.wantStatus {
				t.Fatalf("HTTP %d, want %d: %s", response.Code, tc.wantStatus, response.Body.String())
			}
			if response.Code == http.StatusOK && (response.Header().Get("Cache-Control") != "no-store" || response.Body.String() != "{\"status\":\"driver_library_mismatch\"}\n") {
				t.Fatalf("readiness did not return a fresh, redacted diagnosis: %v %s", response.Header(), response.Body.String())
			}
		})
	}
}

func TestNVIDIAReadinessRejectsBusyAndReleasesCanceledProbe(t *testing.T) {
	service, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, maxConcurrentNVIDIAProbes)
	service.nvidiaProber = func(ctx context.Context) string {
		started <- struct{}{}
		<-ctx.Done()
		// Even if the underlying query returned success at cancellation,
		// the endpoint must not publish it as readiness.
		return nvidiaReady
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	request := func(ctx context.Context) string {
		response := httptest.NewRecorder()
		service.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/agent/v1/nvidia/readiness", nil))
		return response.Body.String()
	}
	done := make(chan string, maxConcurrentNVIDIAProbes)
	for range maxConcurrentNVIDIAProbes {
		go func() { done <- request(ctx) }()
	}
	for range maxConcurrentNVIDIAProbes {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("probe failed to start")
		}
	}
	busyCtx, busyCancel := context.WithCancel(t.Context())
	defer busyCancel()
	busy := make(chan string, 1)
	go func() { busy <- request(busyCtx) }()
	const unavailable = "{\"status\":\"unavailable\"}\n"
	select {
	case got := <-busy:
		if got != unavailable {
			t.Fatalf("saturated endpoint reported %q", got)
		}
	case <-ctx.Done():
		t.Fatal("readiness request queued behind busy probes")
	}
	cancel()
	for range maxConcurrentNVIDIAProbes {
		if got := <-done; got != unavailable {
			t.Fatalf("canceled probe reported %q", got)
		}
	}
	service.nvidiaProber = func(context.Context) string { return nvidiaReady }
	if got := request(t.Context()); got != "{\"status\":\"ready\"}\n" {
		t.Fatalf("probe slots not usable after cancellation: %q", got)
	}
}

func writeNVIDIASMITestScript(t *testing.T, bin, body string) {
	t.Helper()
	script := `#!/bin/sh
[ "$#" = 2 ] && [ "$1" = '--query-gpu=uuid' ] && [ "$2" = '--format=csv,noheader,nounits' ] && [ "$LC_ALL" = C ] || exit 2
` + body + "\n"
	if err := os.WriteFile(filepath.Join(bin, "nvidia-smi"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}
