package instances

import (
	"context"
	"errors"
	"net/http"
	"time"

	"101cloud/backend/internal/platform"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func refreshStateHTTP(c *gin.Context, a *platform.App) (any, error) {
	if err := platform.Decode(c, &struct{}{}); err != nil {
		return nil, err
	}
	id, err := platform.ID(c, "id")
	if err != nil {
		return nil, err
	}
	r, err := platform.Get(a.DB.WithContext(c.Request.Context()), "instances", id, false)
	if err != nil {
		return nil, err
	}
	if !refreshVisible(r) || (!c.GetBool("admin") && platform.Uint(r["user_id"]) != platform.Current(c).ID) {
		return nil, platform.E(404, "not_found", "实例不存在")
	}
	return refreshState(c.Request.Context(), a, platform.DB(c, a), r)
}

func refreshVisible(r platform.Row) bool {
	return r["deleted_at"] == nil && r["creation_failed_at"] == nil
}

func refreshState(ctx context.Context, a *platform.App, db *gorm.DB, snapshot platform.Row) (platform.Row, error) {
	result := platform.Row{"observed_state": platform.Text(snapshot["observed_state"]), "resolved": false}
	blocked := func(reason string) (platform.Row, error) { result["reason"] = reason; return result, nil }
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	id, owner := platform.Uint(snapshot["id"]), platform.Uint(snapshot["user_id"])
	if platform.Text(snapshot["incus_uuid"]) == "" || platform.Text(snapshot["incus_name"]) == "" || platform.Text(snapshot["project_name"]) == "" {
		return blocked("尚无可核实的节点实例身份。")
	}
	recoverable := platform.Text(snapshot["provisioning_state"]) == "unknown" && platform.Text(snapshot["desired_state"]) != "deleted"
	var pendingReason string
	if recoverable {
		active, err := refreshMutationPending(a.DB.WithContext(ctx), id)
		if err != nil {
			return nil, err
		}
		if active {
			pendingReason = "仍有实例操作需要完成或核对。"
		} else {
			j := platform.Job{InstanceID: id, NodeID: platform.Uint(snapshot["node_id"])}
			if err := stuckDeleteQuiescent(context.WithValue(ctx, forceStopObservationKey{}, true), a, j, snapshot); err != nil {
				pendingReason = "无法确认节点上的旧操作已结束。"
			}
		}
	}
	// Timestamp the beginning of the read: do not overwrite a newer collector observation.
	at := a.Time()
	native, _, err := workerObserve(ctx, a, snapshot)
	if nativeMissing(err) {
		return blocked("节点未找到此实例；不会据此删除实例记录。")
	}
	if err != nil {
		return blocked("无法核实节点上的实例身份或读取其状态。")
	}
	if err := stuckDeleteIdentity(snapshot, native); err != nil {
		return blocked("节点实例的归属标记与平台不一致。")
	}
	var state string
	switch platform.Text(native["status"]) {
	case "Running":
		state = "running"
	case "Stopped":
		state = "stopped"
	case "Frozen":
		state = "frozen"
	default:
		return blocked("节点未返回可确认的电源状态。")
	}
	if recoverable && pendingReason == "" && refreshNeedsGPUInventory(native) {
		inventoryCtx, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		if inventory, err := a.Agent(inventoryCtx, platform.Uint(snapshot["node_id"]), http.MethodGet, "/agent/v1/resources", nil); err == nil {
			native[refreshGPUInventoryKey] = inventory
		}
	}
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockOwnerAccount(tx, owner); err != nil {
			return err
		}
		current, err := platform.Get(tx, "instances", id, true)
		if err != nil {
			return err
		}
		if !refreshVisible(current) || platform.Text(current["revision"]) != platform.Text(snapshot["revision"]) || platform.Uint(current["user_id"]) != owner || platform.Uint(current["node_id"]) != platform.Uint(snapshot["node_id"]) || platform.Text(current["incus_uuid"]) != platform.Text(snapshot["incus_uuid"]) || platform.Text(current["project_name"]) != platform.Text(snapshot["project_name"]) || platform.Text(current["incus_name"]) != platform.Text(snapshot["incus_name"]) {
			result["reason"] = "实例状态已变化，请重新核对。"
			return nil
		}
		result["observed_state"] = state
		changes := platform.Row{"observed_state": state, "observed_at": at}
		if platform.Stamp(current["observed_at"]).After(at) {
			if platform.Text(current["observed_state"]) != state {
				result["observed_state"] = platform.Text(current["observed_state"])
				result["reason"] = "实例电源状态已变化，请重新核对。"
				return nil
			}
			clear(changes)
		}
		switch {
		case platform.Text(current["provisioning_state"]) == "ready":
			result["resolved"] = true
		case !recoverable:
			result["reason"] = "实例仍处于交付或删除流程，仅更新节点观测。"
		case pendingReason != "":
			result["reason"] = pendingReason
		default:
			active, err := refreshMutationPending(tx, id)
			if err != nil {
				return err
			}
			delivered, err := creationDelivered(tx, current)
			if err != nil {
				return err
			}
			switch {
			case active:
				result["reason"] = "仍有实例操作需要完成或核对。"
			case !delivered:
				result["reason"] = "尚未确认首次交付，不会仅凭节点状态解除限制。"
			case state != "running" && state != "stopped":
				result["reason"] = "实例当前不处于可恢复运维的电源状态。"
			default:
				reason, err := refreshConsistency(tx, current, native, state)
				if err != nil {
					return err
				}
				if reason != "" {
					result["reason"] = reason
				} else {
					changes["provisioning_state"] = "ready"
					changes["revision"] = gorm.Expr("revision+1")
					result["resolved"] = true
				}
			}
		}
		if len(changes) == 0 {
			return nil
		}
		return tx.Table("instances").Where("id=?", id).Updates(changes).Error
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func refreshMutationPending(db *gorm.DB, id uint64) (bool, error) {
	var count int64
	err := db.Table("tasks").Where("instance_id=? AND (((is_instance_mutation=1 OR task_type IN ('instance.stop','instance.reconcile')) AND status IN ('queued','running','waiting','unknown')) OR ("+platform.RetainedTaskMutationSQL+"))", id).Count(&count).Error
	return count != 0, err
}

func pollInstanceStateRefresh(ctx context.Context, a *platform.App) error {
	var cursor uint64
	var failures []error
	for ctx.Err() == nil {
		var rows []platform.Row
		if err := a.DB.WithContext(ctx).Table("instances").Where("id>? AND provisioning_state='unknown' AND desired_state<>'deleted' AND deleted_at IS NULL AND creation_failed_at IS NULL AND incus_uuid IS NOT NULL", cursor).Order("id").Limit(32).Find(&rows).Error; err != nil {
			return errors.Join(append(failures, err)...)
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			cursor = platform.Uint(r["id"])
			if ctx.Err() != nil {
				return errors.Join(failures...)
			}
			if _, err := refreshState(ctx, a, a.DB, r); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}
