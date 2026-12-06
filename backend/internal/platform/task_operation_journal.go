package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"gorm.io/gorm"
)

// A response may arrive after revocation. Preserve its external identity in the
// original attempt only; this grants no status or resource-write authority.
func (a *App) recordTaskOperation(ctx context.Context, dispatch taskDispatch, nodeID uint64, operation *url.URL) error {
	return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		task, err := Get(tx, "tasks", dispatch.job.ID, true)
		if err != nil {
			return err
		}
		var step Row
		if err = tx.Raw("SELECT * FROM task_steps WHERE task_id=? AND step_key=? AND attempt=? FOR UPDATE", dispatch.job.ID, dispatch.key, dispatch.job.LeaseGeneration).Scan(&step).Error; err != nil {
			return err
		}
		if Uint(step["id"]) == 0 {
			return errors.New("native dispatch omitted durable step intent")
		}
		if old := Text(step["operation_id"]); old != "" && old != operation.String() {
			return errors.New("native operation identity changed within one attempt")
		}
		changes := Row{"operation_id": operation.String(), "node_id": nodeID, "project_name": operation.Query().Get("project")}
		status := Text(step["status"])
		if Uint(task["lease_generation"]) == dispatch.job.LeaseGeneration && Text(task["status"]) == "running" && Stamp(task["lease_until"]).After(a.Time()) && (status == "running" || status == "waiting" || status == "unknown") {
			changes["status"] = "waiting"
		}
		return tx.Table("task_steps").Where("id=?", step["id"]).Updates(changes).Error
	})
}

// NativeOperationError describes a verified terminal non-success, not an HTTP
// error, timeout, missing operation, or other observation failure.
type NativeOperationError struct {
	status int
}

func (e *NativeOperationError) Error() string { return e.Unwrap().Error() }

func (e *NativeOperationError) Unwrap() error {
	return EDetails(409, "operation_failed", "Incus 原生操作已结束但未成功；请核对实例当前状态，不要重放原操作。", Row{"reason": "native_operation_terminal_non_success", "native_status_code": e.status})
}

// NativeOperationFailure extracts the safe status from a successful Incus read.
// Incus defines Failure (400) and Cancelled (401) as terminal non-successes.
func NativeOperationFailure(result map[string]any) *NativeOperationError {
	if result["type"] == "error" {
		return nil
	}
	m, _ := result["metadata"].(map[string]any)
	switch m["status_code"] {
	case json.Number("400"):
		return &NativeOperationError{status: 400}
	case json.Number("401"):
		return &NativeOperationError{status: 401}
	}
	return nil
}

// RetainedTaskOperationFailure does not infer an Incus outcome from step status
// or task error_code, which may also describe orchestration failures.
func RetainedTaskOperationFailure(step Row) *NativeOperationError {
	if Text(step["operation_id"]) == "" {
		return nil
	}
	var evidence struct {
		Status int `json:"native_terminal_failure_status"`
	}
	if json.Unmarshal([]byte(Text(step["result_redacted"])), &evidence) != nil || (evidence.Status != 400 && evidence.Status != 401) {
		return nil
	}
	return &NativeOperationError{status: evidence.Status}
}

// RecordTaskOperationFailure appends evidence to the observed attempt, even
// after a lease expires. Only the original live lease can close that step.
func (a *App) RecordTaskOperationFailure(ctx context.Context, step Row, failure *NativeOperationError) error {
	return a.recordTaskOperationNonSuccess(ctx, step, "$.native_terminal_failure_status", failure.status, failure)
}

// RecordTaskInitializationExit retains the validated nonzero process exit even
// if the worker crashes before it has gathered initialization diagnostics.
func (a *App) RecordTaskInitializationExit(ctx context.Context, step Row, exit int64) error {
	return a.recordTaskOperationNonSuccess(ctx, step, "$.native_initialization_exit_code", int(exit), nil)
}

func (a *App) recordTaskOperationNonSuccess(ctx context.Context, step Row, field string, value int, failure error) error {
	journal, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return a.DB.WithContext(journal).Transaction(func(tx *gorm.DB) error {
		task, err := Get(tx, "tasks", Uint(step["task_id"]), true)
		if err != nil {
			return err
		}
		var original Row
		if err = tx.Raw("SELECT * FROM task_steps WHERE task_id=? AND step_key=? AND attempt=? FOR UPDATE", task["id"], step["step_key"], step["attempt"]).Scan(&original).Error; err != nil {
			return err
		}
		if Uint(original["id"]) == 0 || Text(original["operation_id"]) == "" || Text(original["operation_id"]) != Text(step["operation_id"]) || Uint(original["node_id"]) != Uint(step["node_id"]) {
			return errors.New("observed native operation identity changed")
		}
		if field == "$.native_terminal_failure_status" {
			if previous := RetainedTaskOperationFailure(original); previous != nil && previous.status != value {
				return errors.New("observed native operation terminal state changed")
			}
		}
		changes := Row{"result_redacted": gorm.Expr("JSON_SET(COALESCE(result_redacted, JSON_OBJECT()), ?, ?)", field, value)}
		switch Text(original["status"]) {
		case "running", "waiting", "unknown":
			if failure != nil && Text(task["status"]) == "running" && Uint(task["lease_generation"]) == Uint(step["attempt"]) && Stamp(task["lease_until"]).After(a.Time()) {
				b, err := json.Marshal(PublicError(failure, false))
				if err != nil {
					return err
				}
				changes["status"], changes["finished_at"], changes["error_code"] = "failed", a.Time(), "operation_failed"
				changes["result_redacted"] = gorm.Expr("JSON_SET(COALESCE(result_redacted, JSON_OBJECT()), ?, ?, '$.error', JSON_EXTRACT(?, '$'))", field, value, string(b))
			}
		}
		return tx.Table("task_steps").Where("id=?", original["id"]).Updates(changes).Error
	})
}
