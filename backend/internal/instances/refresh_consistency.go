package instances

import (
	"errors"
	"strconv"

	"101cloud/backend/internal/platform"
	"gorm.io/gorm"
)

const (
	refreshGPUInventoryKey = "_refresh_gpu_inventory"
	refreshResourcesDrift  = "节点上的 CPU、内存或根磁盘配置与平台记录不一致。"
	refreshGPUUnverified   = "无法核实节点上的 GPU 设备标识。"
	refreshGPUDrift        = "节点上的 GPU 设备与平台分配记录不一致，或分配尚未确认。"
	refreshBillingDrift    = "实例状态与计费记录不一致，请等待对账或联系管理员。"
	refreshBillingPolicy   = "无法核实实例的计费策略。"
)

func refreshNeedsGPUInventory(native platform.Row) bool {
	devices, _ := native["expanded_devices"].(map[string]any)
	for _, raw := range devices {
		d, _ := raw.(map[string]any)
		if platform.Text(d["type"]) == "gpu" {
			return true
		}
	}
	return false
}

// The caller holds the owner and instance locks. Native metadata and optional
// live GPU inventory have already been read; no resource or billing writes are
// permitted here.
func refreshConsistency(db *gorm.DB, r, native platform.Row, state string) (string, error) {
	if !refreshResourcesMatch(r, native) {
		return refreshResourcesDrift, nil
	}
	inventory, _ := native[refreshGPUInventoryKey].(map[string]any)
	actual, err := configuredGPUUUIDs(native, inventory)
	if err != nil {
		return refreshGPUUnverified, nil
	}
	var allocations []platform.Row
	if err = db.Table("gpu_allocations ga").Select("ga.id,ga.status,ga.configured,g.uuid").
		Joins("JOIN node_gpus g ON g.id=ga.gpu_id").Where("ga.instance_id=? AND ga.active_slot=1", r["id"]).Find(&allocations).Error; err != nil {
		return "", err
	}
	gpuIDs, match := refreshGPUAllocations(actual, allocations)
	if !match {
		return refreshGPUDrift, nil
	}
	return refreshBillingConsistency(db, r, state, gpuIDs)
}

func refreshResourcesMatch(r, native platform.Row) bool {
	if !workerResourcesMatch(native, platform.Uint(r["vcpus"]), platform.Text(r["memory_bytes"]), platform.Text(r["disk_bytes"])) {
		return false
	}
	devices := object(native["expanded_devices"])
	root := object(devices["root"])
	return platform.Text(root["type"]) == "disk" && platform.Text(root["path"]) == "/" &&
		platform.Text(root["source"]) == "" && platform.Text(root["pool"]) == platform.Text(r["storage_pool"])
}

func refreshGPUAllocations(actual []string, allocations []platform.Row) (map[uint64]bool, bool) {
	if len(actual) != len(allocations) {
		return nil, false
	}
	if len(actual) == 0 {
		return nil, true
	}
	missing := make(map[string]bool, len(actual))
	for _, uuid := range actual {
		missing[uuid] = true
	}
	ids := make(map[uint64]bool, len(allocations))
	for _, a := range allocations {
		uuid := platform.Text(a["uuid"])
		if platform.Text(a["status"]) != "active" || !platform.Bool(a["configured"]) || !missing[uuid] {
			return nil, false
		}
		delete(missing, uuid)
		ids[platform.Uint(a["id"])] = true
	}
	return ids, true
}
func refreshBillingConsistency(db *gorm.DB, r platform.Row, state string, gpuIDs map[uint64]bool) (string, error) {
	var sessions []platform.Row
	if err := db.Table("usage_sessions").Select("charge_kind,gpu_allocation_id,metering_state,billing_mode,config_snapshot").
		Where("instance_id=? AND status='active'", r["id"]).Find(&sessions).Error; err != nil {
		return "", err
	}
	mode := platform.Text(r["billing_mode"])
	if state == "stopped" && len(sessions) == 0 {
		return "", nil
	}
	if len(sessions) == 0 {
		if mode == "admin_exempt" {
			// Exempt lifecycle events do not create sessions unless the owner
			// has an explicitly configured credit account.
			var accountIDs []uint64
			if err := db.Table("credit_accounts").Where("user_id=?", r["user_id"]).Limit(1).Pluck("id", &accountIDs).Error; err != nil {
				return "", err
			}
			if len(accountIDs) == 0 {
				return "", nil
			}
		}
		return refreshBillingDrift, nil
	}

	// Match the instance's frozen economic policy, not the wallet's allowance
	// policy. Only compute and configured GPUs are always metered while running.
	var p platform.Row
	err := db.Table("policy_versions").Select("config").Where("kind='credit' AND source_id=?", r["credit_policy_version_id"]).Take(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return refreshBillingPolicy, nil
	}
	if err != nil {
		return "", err
	}
	storageMode := platform.Text(object(p["config"])["storage_charge_mode"])
	if storageMode != "free" && storageMode != "running_only" {
		return refreshBillingPolicy, nil
	}
	if !refreshBillingSessionsMatch(r, state, storageMode == "running_only", gpuIDs, sessions) {
		return refreshBillingDrift, nil
	}
	return "", nil
}

func refreshBillingSessionsMatch(r platform.Row, state string, meterStorage bool, gpuIDs map[uint64]bool, sessions []platform.Row) bool {
	mode := platform.Text(r["billing_mode"])
	running := state == "running"
	metering := "held"
	if running {
		metering = "running"
	}
	compute, storage, gpus := false, false, 0
	for _, s := range sessions {
		// Reservations can legitimately survive a STOP observation, but only
		// while held: they are not metering actual usage.
		if platform.Text(s["metering_state"]) != metering || platform.Text(s["billing_mode"]) != mode {
			return false
		}
		switch platform.Text(s["charge_kind"]) {
		case "base_compute":
			if !refreshSessionResourcesMatch(r, s, "vcpus", "memory_bytes") {
				return false
			}
			compute = true
		case "storage":
			if !meterStorage || !refreshSessionResourcesMatch(r, s, "disk_bytes") {
				return false
			}
			storage = true
		case "gpu":
			if !gpuIDs[platform.Uint(s["gpu_allocation_id"])] {
				return false
			}
			gpus++
		}
	}
	return !running || (compute && storage == meterStorage && gpus == len(gpuIDs))
}

func refreshSessionResourcesMatch(r, s platform.Row, keys ...string) bool {
	cfg := object(s["config_snapshot"])
	for _, key := range keys {
		value, err := strconv.ParseUint(platform.Text(cfg[key]), 10, 64)
		if err != nil || value != platform.Uint(r[key]) {
			return false
		}
	}
	return true
}
