package instances

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"101cloud/backend/internal/billing"
	"101cloud/backend/internal/platform"
	"gorm.io/gorm"
)

// Only the verified cleanup worker may pass authority into nested stop/delete
// operations; queued user jobs cannot inherit retirement privileges.
type creationCleanupAuthorityKey struct{}

// A failure is retirement, not deletion. The marker, desired-state fence and
// financial cancellation commit together; physical reclamation has its own journal.
func runCreate(ctx context.Context, a *platform.App, j platform.Job) (cause error) {
	defer func() {
		if recover() != nil {
			cause = platform.Unknown(errors.New("creation execution interrupted"))
		}
		if cause == nil {
			return
		}
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := markFailedCreation(finish, a, j, cause, false); err != nil {
			platform.LogError("retire failed creation", err)
		}
	}()
	return runCreateWork(ctx, a, j)
}

func creationDelivered(db *gorm.DB, r platform.Row) (bool, error) {
	if platform.Bool(object(r["incus_config_snapshot"])["creation_delivered"]) {
		return true, nil
	}
	var count int64
	err := db.Table("tasks t").Where("t.instance_id=? AND ((t.task_type='instance.create' AND t.status='succeeded') OR EXISTS (SELECT 1 FROM task_steps s WHERE s.task_id=t.id AND s.step_key='create.verify' AND s.status='succeeded'))", r["id"]).Count(&count).Error
	return count != 0, err
}

func confirmedCreationFailure(cause error) error {
	public := platform.PublicError(cause, true)
	details := object(public["details"])
	if details == nil {
		details = map[string]any{}
	}
	details["creation_failure_confirmed"] = true
	return platform.EDetails(409, platform.Text(public["code"]), platform.Text(public["message"]), details)
}

func creationDefiniteError(cause error) bool {
	var failure *platform.NativeOperationError
	if errors.As(cause, &failure) {
		return true
	}
	if cause == nil {
		return false
	}
	details := object(platform.PublicError(cause, true)["details"])
	if platform.Bool(details["creation_failure_confirmed"]) {
		return true
	}
	switch platform.Text(details["reason"]) {
	case "script_exit_nonzero", "cloud_init_errors", "ssh_host_key_generation_missing_tool", "required_tool_missing", "completion_marker_missing", "root_password_not_ready", "cloud_init_degraded", "command_terminated", "template_status_mismatch", "template_hash_mismatch", "template_timeout_invalid":
		return true
	}
	return false
}

// Older initialization workers recorded the validated, nonzero process exit in
// the safe error details. A failed status alone is not proof of a native exit.
func provenLegacyInitializationFailure(step platform.Row) bool {
	key := platform.Text(step["step_key"])
	if !initializationStage(key) || platform.Text(step["status"]) != "failed" || !strings.HasPrefix(platform.Text(step["error_code"]), "initialization_") {
		return false
	}
	e := platform.StoredTaskError(step["result_redacted"], "failed", platform.Text(step["error_code"]))
	d := object(e["details"])
	exit, ok := d["exit_code"].(float64)
	return platform.Text(d["stage"]) == key && ok && exit >= 1 && exit <= 255 && exit == float64(int(exit))
}

func retainedInitializationExit(step platform.Row) (int64, bool) {
	if !initializationStage(platform.Text(step["step_key"])) || platform.Text(step["operation_id"]) == "" {
		return 0, false
	}
	var evidence struct {
		Exit int64 `json:"native_initialization_exit_code"`
	}
	if json.Unmarshal([]byte(platform.Text(step["result_redacted"])), &evidence) != nil || evidence.Exit < 1 || evidence.Exit > 255 {
		return 0, false
	}
	return evidence.Exit, true
}

func creationOperationRef(step, instance platform.Row) (string, error) {
	if node := platform.Uint(step["node_id"]); node != 0 && node != platform.Uint(instance["node_id"]) {
		return "", unresolvedStuckSubmission()
	}
	op := platform.Text(step["operation_id"])
	if platform.Text(step["step_key"]) == "gpu.configure" && !strings.HasPrefix(op, "/1.0/operations/") {
		op = "/1.0/operations/" + url.PathEscape(op)
	}
	ref, err := url.Parse(op)
	if err != nil || ref.IsAbs() || ref.Host != "" || ref.Fragment != "" || !strings.HasPrefix(ref.Path, "/1.0/operations/") {
		return "", unresolvedStuckSubmission()
	}
	if id := strings.TrimPrefix(ref.Path, "/1.0/operations/"); id == "" || id == "." || id == ".." || strings.Contains(id, "/") {
		return "", unresolvedStuckSubmission()
	}
	project := platform.Text(instance["project_name"])
	q, err := url.ParseQuery(ref.RawQuery)
	if err != nil || (q.Get("project") != "" && q.Get("project") != project) {
		return "", unresolvedStuckSubmission()
	}
	q.Set("project", project)
	ref.RawQuery = q.Encode()
	return ref.String(), nil
}

func cleanupMissingTerminalProof() error {
	return platform.EDetails(409, "cleanup_native_terminal_proof_missing", "Incus 已找不到原操作，而平台没有保留其已结束的证据。清理尚未完成，资源仍保留。", platform.Row{"reason": "missing_native_terminal_evidence", "action": "请管理员核对节点的原生操作记录，确认并恢复缺失证据后协调此清理任务；不要重放原任务或仅凭 404 释放资源。"})
}

const creationCleanupProofAttempts = 5

func creationCleanupRetryDelay(attempt uint64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	return min(15*time.Minute, 30*time.Second<<min(attempt-1, 5))
}

func creationCleanupPublicError(cause error, attempt uint64, now time.Time) error {
	public := platform.PublicError(cause, true)
	code := platform.Text(public["code"])
	details := object(public["details"])
	next := now.Add(creationCleanupRetryDelay(attempt))
	switch code {
	case "cleanup_native_submission_unknown", "cleanup_native_terminal_proof_missing", "gpu_reclamation_unverified", "cleanup_identity_unverified":
		if attempt >= creationCleanupProofAttempts {
			details["requires_admin_reconcile"] = true
			next = time.Time{}
		}
	case "operation_failed":
		if details["reason"] == "native_operation_terminal_non_success" && attempt >= creationCleanupProofAttempts {
			details["requires_admin_reconcile"] = true
			details["action"] = "请管理员核对 Incus 当前状态，确认清理目标符合安全条件后协调原清理任务；不要重放已失败的节点请求。"
			next = time.Time{}
		}
	}
	if !next.IsZero() {
		details["retry_after"] = next.UTC().Format(time.RFC3339Nano)
	}
	safe := platform.EDetails(409, code, platform.Text(public["message"]), details)
	return platform.UnknownUntil(safe, next)
}

func creationCleanupRequiresAdmin(task platform.Row) bool {
	e := platform.StoredTaskError(task["result_redacted"], platform.Text(task["status"]), platform.Text(task["error_code"]))
	return object(e["details"])["requires_admin_reconcile"] == true
}

func markFailedCreation(ctx context.Context, a *platform.App, j platform.Job, cause error, definite bool) error {
	if j.Type != "instance.create" {
		return nil
	}
	return a.DB.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if err := lockOwnerAccount(db, j.UserID); err != nil {
			return err
		}
		r, err := platform.Get(db, "instances", j.InstanceID, true)
		if err != nil {
			return err
		}
		if platform.Uint(r["user_id"]) != j.UserID || platform.Uint(r["node_id"]) != j.NodeID {
			return errors.New("failed creation ownership changed")
		}
		if r["deleted_at"] != nil {
			return nil
		}
		if r["creation_failed_at"] != nil {
			return nil
		}
		delivered, err := creationDelivered(db, r)
		if err != nil || delivered {
			return err
		}
		var sources []platform.Row
		if err = locked(db).Table("tasks").Where("instance_id=? AND task_type='instance.create'", j.InstanceID).Order("id").Find(&sources).Error; err != nil {
			return err
		}
		if len(sources) != 1 {
			return nil
		}
		source := sources[0]
		if platform.Text(source["status"]) == "cancelled" {
			return nil
		}
		if platform.Uint(source["user_id"]) != j.UserID || platform.Uint(source["node_id"]) != j.NodeID {
			return errors.New("original creation ownership changed")
		}
		if platform.Text(source["status"]) == "running" || platform.Uint(source["id"]) != j.ID {
			if err = workerLease(a, db, j); err != nil {
				return err
			}
		}
		// A reconciliation wrapper cannot retire an unrelated or currently live source.
		if platform.Uint(source["id"]) != j.ID && platform.Text(source["status"]) == "running" {
			return nil
		}
		if !definite && !creationDefiniteError(cause) {
			var failedSteps []platform.Row
			if err = db.Table("task_steps").Where("task_id=? AND status='failed' AND step_key IN ?", source["id"], []string{"init.template", "login.cloud-ready", "init.cloud-ready"}).Find(&failedSteps).Error; err != nil {
				return err
			}
			for _, step := range failedSteps {
				if _, proven := retainedInitializationExit(step); proven || provenLegacyInitializationFailure(step) {
					definite = true
					break
				}
			}
		}
		releasedPreflight := platform.Text(r["provisioning_state"]) == "failed" && platform.Text(r["incus_uuid"]) == "" && platform.Bool(object(r["incus_config_snapshot"])["creation_reservations_released"])
		known := definite || creationDefiniteError(cause) || releasedPreflight
		if !known {
			return nil
		}
		now := a.Time()
		state := "pending"
		if r["deleted_at"] != nil {
			state = "completed"
		}
		changes := platform.Row{"creation_failed_at": now, "creation_failure_task_id": source["id"], "creation_cleanup_state": state, "desired_state": "deleted", "provisioning_state": "failed", "revision": gorm.Expr("revision+1")}
		if err = db.Table("instances").Where("id=? AND creation_failed_at IS NULL", r["id"]).Updates(changes).Error; err != nil {
			return err
		}
		r["creation_failed_at"] = now
		r["creation_failure_task_id"] = source["id"]
		if err = billing.CancelFailedCreation(ctx, db, r, now); err != nil {
			return err
		}
		taskChanges := platform.Row{"is_instance_mutation": false, "revision": gorm.Expr("revision+1")}
		if platform.Text(source["status"]) != "running" {
			if native := platform.PublicError(cause, false); object(native["details"])["reason"] == "native_operation_terminal_non_success" {
				taskChanges["error_code"] = native["code"]
				taskChanges["result_redacted"] = gorm.Expr("JSON_SET(COALESCE(result_redacted, JSON_OBJECT()), '$.error', JSON_EXTRACT(?, '$'))", jsonText(native))
			}
			taskChanges["status"] = "failed"
			taskChanges["finished_at"] = now
		}
		return db.Table("tasks").Where("id=?", source["id"]).Updates(taskChanges).Error
	})
}

// discovery is deliberately limited to never-delivered failed create tasks. A
// lost response, disconnected node or UI timeout is not proof of failed creation.
func pollFailedCreations(ctx context.Context, a *platform.App) error {
	var candidates []platform.Row
	if err := a.DB.WithContext(ctx).Table("tasks t").Select("t.*").Joins("JOIN instances i ON i.id=t.instance_id").Where("t.task_type='instance.create' AND t.status IN ('failed','unknown') AND i.creation_failed_at IS NULL AND i.deleted_at IS NULL AND i.desired_state<>'deleted' AND NOT EXISTS (SELECT 1 FROM tasks delivered WHERE delivered.instance_id=i.id AND delivered.task_type='instance.create' AND delivered.status='succeeded')").Order("t.id").Find(&candidates).Error; err != nil {
		return err
	}
	var failures []error
	for _, source := range candidates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		job := platform.Job{ID: platform.Uint(source["id"]), Type: "instance.create", InstanceID: platform.Uint(source["instance_id"]), UserID: platform.Uint(source["user_id"]), NodeID: platform.Uint(source["node_id"]), LeaseGeneration: platform.Uint(source["lease_generation"])}
		definite := false
		cause := platform.StoredTaskError(source["result_redacted"], platform.Text(source["status"]), platform.Text(source["error_code"]))
		var safeCause error
		if cause != nil {
			safeCause = platform.EDetails(409, platform.Text(cause["code"]), platform.Text(cause["message"]), platform.Row(object(cause["details"])))
		}
		if !creationDefiniteError(safeCause) {
			instance, err := workerInstance(ctx, a, job)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			var steps []platform.Row
			if err := a.DB.WithContext(ctx).Table("task_steps").Where("task_id=? AND (status='failed' OR operation_id IS NOT NULL)", job.ID).Find(&steps).Error; err != nil {
				failures = append(failures, err)
				continue
			}
			for _, step := range steps {
				if _, proven := retainedInitializationExit(step); proven || provenLegacyInitializationFailure(step) {
					definite = true
					break
				}
				if failure := platform.RetainedTaskOperationFailure(step); failure != nil && platform.Text(step["status"]) != "succeeded" {
					definite, safeCause = true, failure
					break
				}
				if platform.Text(step["operation_id"]) == "" || platform.Text(step["status"]) == "succeeded" {
					continue
				}
				op, err := creationOperationRef(step, instance)
				if err != nil {
					continue
				}
				probe, cancel := context.WithTimeout(ctx, 5*time.Second)
				v, err := a.Agent(probe, job.NodeID, http.MethodGet, op, nil)
				cancel()
				if err != nil {
					continue
				}
				if failure := platform.NativeOperationFailure(v); failure != nil {
					if err := a.RecordTaskOperationFailure(ctx, step, failure); err != nil {
						failures = append(failures, err)
						continue
					}
					definite, safeCause = true, failure
					break
				}
				m, err := workerMetadata(v)
				if err != nil {
					continue
				}
				if initializationStage(platform.Text(step["step_key"])) && m["status_code"] == json.Number("200") {
					if exit, known := initializationExit(m); known && exit != 0 {
						if err := a.RecordTaskInitializationExit(ctx, step, exit); err != nil {
							failures = append(failures, err)
							continue
						}
						definite = true
						break
					}
				}
			}
		}
		if err := markFailedCreation(ctx, a, job, safeCause, definite); err != nil {
			failures = append(failures, err)
		}
	}
	var retired []platform.Row
	if err := a.DB.WithContext(ctx).Table("instances").Where("creation_failed_at IS NOT NULL AND creation_cleanup_state<>'completed'").Order("id").Find(&retired).Error; err != nil {
		return err
	}
	for _, r := range retired {
		err := a.DB.WithContext(ctx).Transaction(func(db *gorm.DB) error {
			if err := lockOwnerAccount(db, platform.Uint(r["user_id"])); err != nil {
				return err
			}
			current, err := platform.Get(db, "instances", platform.Uint(r["id"]), true)
			if err != nil {
				return err
			}
			var explicitCleanup int64
			if err := db.Table("tasks").Where("instance_id=? AND task_type='instance.delete' AND JSON_EXTRACT(parameters_redacted,'$.cleanup_stuck')=true", r["id"]).Count(&explicitCleanup).Error; err != nil || explicitCleanup != 0 || current["deleted_at"] != nil {
				return err
			}
			if platform.Text(current["creation_cleanup_state"]) == "completed" {
				return nil
			}
			// Do not run alongside a live/queued mutation, including an administrator's
			// reconciliation wrapper. The old unknown mutation slot is handed over only
			// after all of its external operations have become quiescent.
			var active int64
			if err = db.Table("tasks").Where("instance_id=? AND (status IN ('queued','running','waiting') OR (is_instance_mutation=1 AND status='cancelled' AND error_code='task_force_stopped') OR (is_instance_mutation=1 AND status='unknown' AND task_type<>'instance.creation_cleanup'))", r["id"]).Count(&active).Error; err != nil || active != 0 {
				return err
			}
			var cleanup []platform.Row
			if err = locked(db).Table("tasks").Where("instance_id=? AND task_type='instance.creation_cleanup'", r["id"]).Order("id DESC").Limit(1).Find(&cleanup).Error; err != nil {
				return err
			}
			if len(cleanup) > 0 {
				task := cleanup[0]
				status := platform.Text(task["status"])
				if (status != "failed" && status != "unknown") || creationCleanupRequiresAdmin(task) || platform.Stamp(task["next_attempt_at"]).After(a.Time()) {
					return nil
				}
				changes := platform.Row{"status": "queued", "finished_at": nil, "lease_owner": nil, "lease_until": nil, "revision": gorm.Expr("revision+1")}
				if task["next_attempt_at"] == nil && platform.Text(task["error_code"]) == "lease_expired" {
					changes["next_attempt_at"] = a.Time().Add(creationCleanupRetryDelay(platform.Uint(task["attempt_count"])))
				}
				// Requeue only the existing task: unresolved mutations retain their journal.
				return db.Table("tasks").Where("id=?", task["id"]).Updates(changes).Error
			}
			_, err = platform.Enqueue(db, "instance.creation_cleanup", platform.Uint(r["user_id"]), platform.Uint(r["node_id"]), platform.Uint(r["id"]), true, platform.Row{"force": true})
			return err
		})
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// No new mutation may race a late create/start/exec. Ambiguous dispatch without
// an operation ID cannot be repaired by replaying it or trusting a single 404.
func creationQuiescent(ctx context.Context, a *platform.App, j platform.Job) error {
	instance, err := workerInstance(ctx, a, j)
	if err != nil {
		return err
	}
	var steps []platform.Row
	if err := a.DB.WithContext(ctx).Table("task_steps s").Select("s.*").Joins("JOIN tasks t ON t.id=s.task_id").Where("t.instance_id=? AND (t.task_type<>'instance.creation_cleanup' OR (t.id=? AND s.step_key='state.stop'))", j.InstanceID, j.ID).Find(&steps).Error; err != nil {
		return err
	}
	for _, step := range steps {
		key, status, op := platform.Text(step["step_key"]), platform.Text(step["status"]), platform.Text(step["operation_id"])
		if key == "create.preflight" || key == "create.verify" || key == "delete.verify_reclamation" || key == "delete.finalize" {
			continue
		}
		if op == "" {
			if platform.Bool(object(step["result_redacted"])["native_dispatch_started"]) && status != "succeeded" {
				return unresolvedStuckSubmission()
			}
			if status == "succeeded" || (status == "cancelled" && platform.Text(step["error_code"]) != "task_force_stopped") || platform.Bool(object(step["result_redacted"])["native_dispatch_fenced"]) {
				continue
			}
			return unresolvedStuckSubmission()
		}
		op, err := creationOperationRef(step, instance)
		if err != nil {
			return err
		}
		v, err := a.Agent(ctx, j.NodeID, http.MethodGet, op, nil)
		if nativeMissing(err) {
			// A typed 404 alone is not evidence; project enumeration and
			// post-delete GPU evidence are still required even with proof.
			if _, proven := retainedInitializationExit(step); proven || status == "succeeded" || platform.RetainedTaskOperationFailure(step) != nil || provenLegacyInitializationFailure(step) {
				continue
			}
			return cleanupMissingTerminalProof()
		}
		if err != nil {
			return err
		}
		if failure := platform.NativeOperationFailure(v); failure != nil {
			if err = a.RecordTaskOperationFailure(ctx, step, failure); err != nil {
				return err
			}
			continue
		}
		m, err := workerMetadata(v)
		if err != nil {
			return err
		}
		if v["type"] == "error" || m["status_code"] != json.Number("200") {
			return platform.EDetails(409, "cleanup_native_operation_unsettled", "尚未确认原 Incus 操作已结束，清理将继续等待。", platform.Row{"reason": "native_operation_not_terminal"})
		}
		if initializationStage(key) {
			if exit, known := initializationExit(m); known && exit != 0 {
				if err = a.RecordTaskInitializationExit(ctx, step, exit); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// The administrator's wrapper claims and requeues the original cleanup under
// row locks; it never executes native work or reports the source as reconciled.
func reconcileCreationCleanup(ctx context.Context, a *platform.App, j platform.Job, sourceID uint64, sourceRevision string) error {
	return a.DB.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if err := lockOwnerAccount(db, j.UserID); err != nil {
			return err
		}
		instance, err := platform.Get(db, "instances", j.InstanceID, true)
		if err != nil {
			return err
		}
		task, err := platform.Get(db, "tasks", sourceID, true)
		if err != nil {
			return err
		}
		if platform.Text(task["task_type"]) != "instance.creation_cleanup" || platform.Text(task["status"]) != "unknown" || platform.Text(task["revision"]) != sourceRevision || platform.Uint(task["instance_id"]) != j.InstanceID || platform.Uint(task["user_id"]) != j.UserID || platform.Uint(task["node_id"]) != j.NodeID || platform.Uint(instance["user_id"]) != j.UserID || platform.Uint(instance["node_id"]) != j.NodeID || instance["creation_failed_at"] == nil || platform.Text(instance["desired_state"]) != "deleted" {
			return conflict("invalid_recovery_source", "Failed-creation cleanup source changed or is no longer eligible")
		}
		if err = workerLease(a, db, j); err != nil {
			return err
		}
		var active int64
		if err = db.Table("tasks").Where("instance_id=? AND id<>? AND is_instance_mutation=1 AND status IN ('queued','running','waiting','unknown')", j.InstanceID, task["id"]).Count(&active).Error; err != nil {
			return err
		}
		if active != 0 {
			return conflict("instance_busy", "Another instance mutation still owns the cleanup target")
		}
		if err = db.Table("tasks").Where("id=?", task["id"]).Updates(platform.Row{"status": "queued", "next_attempt_at": nil, "lease_owner": nil, "lease_until": nil, "revision": gorm.Expr("revision+1")}).Error; err != nil {
			return err
		}
		return db.Table("tasks").Where("id=?", j.ID).Updates(platform.Row{"phase": "cleanup.requeued", "result_redacted": jsonText(platform.Row{"source_task_id": platform.Text(task["id"]), "cleanup_requeued": true}), "revision": gorm.Expr("revision+1")}).Error
	})
}

func creationCleanupSummary(db *gorm.DB, instance platform.Row, status, billingStatus string) (platform.Row, string, error) {
	summary := platform.Row{"status": status, "billing_status": billingStatus, "instance_name": platform.Text(instance["logical_name"])}
	if status == "completed" {
		if billingStatus == "refunded" {
			return summary, "inspect_failure", nil
		}
		return summary, "wait_cleanup", nil
	}
	var tasks []platform.Row
	if err := db.Table("tasks").Select("id,status,error_code,result_redacted").Where("instance_id=? AND task_type='instance.creation_cleanup'", instance["id"]).Order("id DESC").Limit(1).Find(&tasks).Error; err != nil {
		return nil, "", err
	}
	if len(tasks) != 0 {
		task := tasks[0]
		summary["task_id"] = platform.Text(task["id"])
		if e := platform.StoredTaskError(task["result_redacted"], platform.Text(task["status"]), platform.Text(task["error_code"])); e != nil {
			summary["error"] = e
			if object(e["details"])["requires_admin_reconcile"] == true {
				return summary, "administrator_reconcile", nil
			}
		}
	}
	return summary, "wait_cleanup", nil
}

func runCreationCleanup(ctx context.Context, a *platform.App, j platform.Job) (cause error) {
	authorized := false
	var attempt uint64
	defer func() {
		if recover() != nil {
			cause = platform.Unknown(errors.New("creation cleanup interrupted"))
		}
		if !authorized {
			return
		}
		defer func() {
			if cause != nil {
				cause = creationCleanupPublicError(cause, attempt, a.Time())
			}
		}()
		state := "completed"
		if cause != nil {
			state = "unknown"
		}
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err := a.DB.WithContext(finish).Transaction(func(db *gorm.DB) error {
			if err := lockWorkerAccount(db, a, j, j.UserID); err != nil {
				return err
			}
			return db.Table("instances").Where("id=? AND creation_failed_at IS NOT NULL", j.InstanceID).Update("creation_cleanup_state", state).Error
		})
		if err != nil && cause == nil {
			cause = platform.Unknown(err)
		}
	}()
	r, err := workerInstance(ctx, a, j)
	if err != nil {
		return err
	}
	if r["creation_failed_at"] == nil || platform.Text(r["desired_state"]) != "deleted" {
		return errors.New("cleanup requires retired failed creation")
	}
	task, err := platform.Get(a.DB.WithContext(ctx), "tasks", j.ID, false)
	if err != nil {
		return err
	}
	attempt = platform.Uint(task["attempt_count"])
	authorized = true
	delivered, err := creationDelivered(a.DB.WithContext(ctx), r)
	if err != nil {
		return err
	}
	if delivered {
		return errors.New("delivered instance cannot be creation-cleaned")
	}
	if err = a.DB.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if err := lockWorkerAccount(db, a, j, j.UserID); err != nil {
			return err
		}
		return db.Table("instances").Where("id=?", j.InstanceID).Update("creation_cleanup_state", "cleaning").Error
	}); err != nil {
		return err
	}
	if r["deleted_at"] != nil {
		return nil
	}
	if err = creationQuiescent(ctx, a, j); err != nil {
		return platform.Unknown(err)
	}
	// UUID may not have reached SQL before the original worker crashed. Capture it
	// only after exact platform marker + approved project/name have been verified.
	absent, err := workerAbsent(ctx, a, r)
	if err != nil {
		return platform.Unknown(err)
	}
	if !absent {
		m, _, err := workerObserve(ctx, a, r)
		if err != nil {
			var public *platform.HTTPError
			if !errors.As(err, &public) {
				err = platform.EDetails(409, "cleanup_identity_unverified", "无法核实清理目标的归属或 UUID，资源仍保留。", platform.Row{"reason": "native_instance_identity_unverified", "action": "请管理员核对指定项目、实例名称、UUID 及平台归属标记后协调原清理任务；不要删除身份不明的实例。"})
			}
			return platform.Unknown(err)
		}
		cfg := object(m["expanded_config"])
		if len(cfg) == 0 {
			cfg = object(m["config"])
		}
		if platform.Text(r["incus_uuid"]) == "" {
			if err = a.DB.WithContext(ctx).Transaction(func(db *gorm.DB) error {
				if err := lockWorkerAccount(db, a, j, j.UserID); err != nil {
					return err
				}
				result := db.Table("instances").Where("id=? AND (incus_uuid IS NULL OR incus_uuid='')", r["id"]).Update("incus_uuid", cfg["volatile.uuid"])
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 {
					return errors.New("creation cleanup UUID changed concurrently")
				}
				return nil
			}); err != nil {
				return err
			}
		}
	} else if old, err := workerStep(ctx, a, j, "delete.native"); err != nil {
		return err
	} else if old == nil {
		// Quiescence plus a complete project enumeration establishes absence. Record
		// a delete intent before reusing the normal post-delete GPU reclamation path.
		if err = a.Step(ctx, j, "delete.native", "", "succeeded"); err != nil {
			return err
		}
	}
	j.Type = "instance.delete"
	j.Parameters = json.RawMessage(`{"force":true}`)
	return runDelete(context.WithValue(ctx, creationCleanupAuthorityKey{}, j.ID), a, j)
}
