package node

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const (
	maxConcurrentNVIDIAProbes = 2
	nvidiaProbeTimeout        = 4 * time.Second
	nvidiaProbeWaitDelay      = 100 * time.Millisecond

	nvidiaReady       = "ready"
	nvidiaMismatch    = "driver_library_mismatch"
	nvidiaTimeout     = "timeout"
	nvidiaUnavailable = "unavailable"
)

func (s *Service) nvidiaReadiness(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeError(w, http.StatusBadRequest, "invalid_query", "NVIDIA readiness does not accept query parameters")
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "NVIDIA readiness does not accept a request body")
		return
	}

	// Leave time for exec to close a pipe inherited by a descendant.
	ctx, cancel := context.WithTimeout(r.Context(), nvidiaProbeTimeout-nvidiaProbeWaitDelay)
	defer cancel()

	status := nvidiaUnavailable
	if ctx.Err() == nil {
		// Like IP probes, authenticated readiness requests do not queue when
		// every probe slot is occupied.
		select {
		case s.nvidiaProbeSlots <- struct{}{}:
			defer func() { <-s.nvidiaProbeSlots }()
			status = s.nvidiaProber(ctx)
		default:
		}
	}
	if ctx.Err() != nil {
		status = nvidiaContextStatus(ctx)
	}
	writeJSON(w, http.StatusOK, struct {
		Status string `json:"status"`
	}{status})
}

func probeNVIDIAReadiness(ctx context.Context) string {
	// NVIDIA userspace may try to load a missing kernel module or create
	// device nodes on demand. Probe only the already running stack.
	if !nvidiaDriverPresent() {
		return nvidiaUnavailable
	}
	return queryNVIDIAReadiness(ctx)
}

func nvidiaDriverPresent() bool {
	if state, err := os.ReadFile("/sys/module/nvidia/initstate"); err != nil || !bytes.Equal(bytes.TrimSpace(state), []byte("live")) {
		return false
	}
	if info, err := os.Stat("/dev/nvidiactl"); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	devices, err := filepath.Glob("/dev/nvidia[0-9]*")
	if err != nil {
		return false
	}
	for _, device := range devices {
		if info, err := os.Stat(device); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return true
		}
	}
	return false
}

func queryNVIDIAReadiness(ctx context.Context) string {
	// A version-only command could succeed on a broken driver stack.
	cmd := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=uuid", "--format=csv,noheader,nounits")
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	cmd.WaitDelay = nvidiaProbeWaitDelay
	stdout, stderr := &gpuOutputBuffer{}, &gpuOutputBuffer{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return nvidiaContextStatus(ctx)
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nvidiaTimeout
	}
	if stdout.buffer.Len() == maxGPUOutputBytes || stderr.buffer.Len() == maxGPUOutputBytes {
		return nvidiaUnavailable
	}
	// NVML's fixed diagnostic can be printed on either stream. A generic
	// nvidia-smi error exit code alone does not identify the mismatch.
	mismatch := []byte("Driver/library version mismatch")
	if bytes.Contains(stdout.buffer.Bytes(), mismatch) || bytes.Contains(stderr.buffer.Bytes(), mismatch) {
		return nvidiaMismatch
	}
	if err != nil {
		return nvidiaUnavailable
	}
	data := bytes.TrimSpace(stdout.buffer.Bytes())
	if len(data) == 0 {
		return nvidiaUnavailable
	}
	for len(data) > 0 {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte{'\n'})
		if !gpuUUIDPattern.Match(bytes.TrimSpace(line)) {
			return nvidiaUnavailable
		}
	}
	return nvidiaReady
}

func nvidiaContextStatus(ctx context.Context) string {
	if ctx.Err() == context.DeadlineExceeded {
		return nvidiaTimeout
	}
	return nvidiaUnavailable
}
