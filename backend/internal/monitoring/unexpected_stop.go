package monitoring

import (
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"101cloud/backend/internal/platform"
	"gorm.io/gorm"
)

const unexpectedStopEvent = "instance.unexpected_stop"
const unexpectedStopNotification = "instance_unexpected_stop"

type metricInstanceOwner struct {
	ID, UserID                   uint64
	DesiredState, ObservedState  string
	ProvisioningState            string
	ObservedAt, CreationFailedAt *time.Time
}

// The instance is already locked. The observation, audit and inbox item commit
// together with the unique sample, so collector retries cannot repeat the alert.
func observeMetricInstance(tx *gorm.DB, a *platform.App, owner metricInstanceOwner, node uint64, boot []byte, f metricFrame, uuid, state string, at time.Time, sampleID uint64, stopMaxAge time.Duration) error {
	now := a.Time()
	if !f.Complete || at.After(now) || (owner.ObservedAt != nil && !at.After(*owner.ObservedAt)) {
		return nil
	}
	switch state {
	case "running", "stopped", "frozen", "error", "pending":
	default:
		return nil
	}
	if state == "stopped" && owner.DesiredState == "running" && owner.ObservedState == "running" && owner.ProvisioningState == "ready" && owner.CreationFailedAt == nil && owner.ObservedAt != nil && platform.ObservationFresh(now, *owner.ObservedAt, stopMaxAge) {
		if err := recordUnexpectedStop(tx, owner, node, boot, f, uuid, at, sampleID); err != nil {
			return err
		}
	}
	return tx.Table("instances").Where("id=?", owner.ID).Updates(platform.Row{"observed_state": state, "observed_at": at}).Error
}

func recordUnexpectedStop(tx *gorm.DB, owner metricInstanceOwner, node uint64, boot []byte, f metricFrame, uuid string, at time.Time, sampleID uint64) error {
	// Incus reports the state explicitly in a complete inventory. Process/GPU
	// attribution is expected to be unavailable for a stopped instance.
	// Incomplete observations cannot establish a transition, but need not hide
	// one once a complete sample arrives. The locked running observation must
	// match a complete sample in this boot, without a subsequent sample gap.
	var previous struct{ ID, SampleSequence uint64 }
	samples := tx.Table("instance_metric_samples").Where("node_id=? AND agent_boot_id=? AND instance_id=? AND instance_uuid=?", node, boot, owner.ID, uuid).Session(&gorm.Session{})
	previousAt := *owner.ObservedAt
	err := samples.Select("id,sample_sequence").Where("sampled_at=? AND sample_sequence<? AND collection_complete=1 AND instance_state='running'", previousAt, f.Sequence).
		Order("sample_sequence DESC").Take(&previous).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if missing := f.Sequence - previous.SampleSequence - 1; missing > 0 {
		var intermediate int64
		if err := samples.Where("sample_sequence>? AND sample_sequence<? AND collection_complete=0 AND sampled_at>? AND sampled_at<?", previous.SampleSequence, f.Sequence, previousAt, at).Count(&intermediate).Error; err != nil {
			return err
		}
		if uint64(intermediate) != missing {
			return nil
		}
	}
	// Also cover control-plane stops and reconciliation that do not own the
	// normal mutation slot, and tasks that finished while frames were in flight.
	var task struct{ ID uint64 }
	err = tx.Table("tasks").Select("id").Where("instance_id=?", owner.ID).
		Where(`((is_instance_mutation=1 OR task_type IN ('instance.stop','instance.reconcile'))
			AND (status IN ('queued','running','waiting','unknown') OR (created_at<=? AND finished_at>=?)))
			OR (`+platform.RetainedTaskMutationSQL+`)`, at, previousAt).Take(&task).Error
	if err == nil {
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	id := strconv.FormatUint(owner.ID, 10)
	details, err := json.Marshal(platform.Row{
		"node_id": strconv.FormatUint(node, 10), "desired_state": "running", "previous_state": "running", "observed_state": "stopped",
		"agent_boot_id": f.Boot, "sample_sequence": strconv.FormatUint(f.Sequence, 10), "sample_id": strconv.FormatUint(sampleID, 10),
		"previous_sample_id": strconv.FormatUint(previous.ID, 10), "previous_sampled_at": previousAt.Format(time.RFC3339Nano),
	})
	if err != nil {
		return err
	}
	if err = tx.Table("audit_logs").Create(platform.Row{
		"event_type": unexpectedStopEvent, "resource_type": "instance", "resource_id": owner.ID,
		"result": "succeeded", "result_redacted": string(details), "occurred_at": at,
	}).Error; err != nil {
		return err
	}
	return tx.Table("notifications").Create(platform.Row{
		"user_id": owner.UserID, "type": unexpectedStopNotification, "related_type": "instance", "related_id": owner.ID,
		"message": "检测到实例 #" + id + " 非预期停止。原因尚未确认，平台未自动重启。",
	}).Error
}
