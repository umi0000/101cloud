package instances

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"101cloud/backend/internal/platform"
)

const (
	nvidiaReadinessTimeout = 8 * time.Second
	nvidiaReadinessPath    = "/agent/v1/nvidia/readiness"
)

func workerNVIDIAReady(ctx context.Context, a *platform.App, nodeID uint64) error {
	ctx, cancel := context.WithTimeout(ctx, nvidiaReadinessTimeout)
	defer cancel()

	client, origin, err := a.AgentClient(ctx, nodeID)
	if err != nil {
		return nvidiaReadinessError(ctx, err, "")
	}
	return checkNVIDIAReadiness(ctx, client, origin)
}

func checkNVIDIAReadiness(ctx context.Context, client *http.Client, origin string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+nvidiaReadinessPath, nil)
	if err != nil {
		return nvidiaReadinessError(ctx, err, "")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nvidiaReadinessError(ctx, err, "")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nvidiaReadinessError(ctx, nil, "")
	}

	// A readiness response has one fixed field. Reject unknown or duplicate
	// fields and incomplete or oversized bodies instead of accepting a prefix.
	const maxResponseBytes = 256
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(body) > maxResponseBytes {
		return nvidiaReadinessError(ctx, err, "")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nvidiaReadinessError(ctx, err, "")
	}
	if key, err := decoder.Token(); err != nil || key != "status" {
		return nvidiaReadinessError(ctx, err, "")
	}
	var status string
	if err := decoder.Decode(&status); err != nil {
		return nvidiaReadinessError(ctx, err, "")
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nvidiaReadinessError(ctx, err, "")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nvidiaReadinessError(ctx, err, "")
	}
	return nvidiaReadinessError(ctx, nil, status)
}

func nvidiaReadinessError(ctx context.Context, err error, status string) error {
	var transportError net.Error
	switch {
	case status == "timeout", ctx.Err() == context.DeadlineExceeded, errors.Is(err, context.DeadlineExceeded), errors.As(err, &transportError) && transportError.Timeout():
		return platform.E(http.StatusServiceUnavailable, "nvidia_readiness_timeout", "检查节点 NVIDIA 驱动状态超时，请联系管理员确认节点驱动可用后重试。")
	case ctx.Err() == nil && status == "driver_library_mismatch":
		return platform.E(http.StatusServiceUnavailable, "nvidia_driver_library_mismatch", "节点 NVIDIA 驱动内核模块与用户态库版本不一致，请联系管理员修复后重试。")
	case ctx.Err() == nil && status == "ready":
		return nil
	default:
		return platform.E(http.StatusServiceUnavailable, "nvidia_readiness_unavailable", "无法确认节点 NVIDIA 驱动可用，请联系管理员检查节点驱动和节点代理后重试。")
	}
}
