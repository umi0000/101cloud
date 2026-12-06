package instances

import (
	"strconv"

	"101cloud/backend/internal/platform"
	"gorm.io/gorm"
)

func diskAdmissionError(db *gorm.DB, r platform.Row, code, scope, label string, used, requested, limit uint64) error {
	owner := platform.Uint(r["user_id"])
	reservations := platform.DiskQuotaReservations(db).Where("id<>?", platform.Uint(r["id"]))
	var action string
	switch scope {
	case "user_quota":
		reservations = reservations.Where("user_id=?", owner)
		action = "请减少申请量、删除不再需要的实例，或联系管理员调整用户配额。"
	case "node_capacity":
		reservations = reservations.Where("node_id=?", r["node_id"])
		action = "请减少申请量或选择其他节点。"
	case "resident_capacity":
		reservations = reservations.Where("node_id=? AND product_type='custom'", r["node_id"])
		action = "请减少申请量、选择其他节点，或联系管理员调整常驻资源预算。"
	}

	var usage platform.Row
	if err := reservations.Session(&gorm.Session{}).Select(platform.FailedDiskQuotaSum).Scan(&usage).Error; err != nil {
		return err
	}
	failed := platform.Uint(usage["failed_disk_bytes"])
	actor := platform.DiskQuotaActor(db)
	if failed > 0 {
		if actor.Role == "admin" {
			action += "失败实例仍占用磁盘配额，请查看关联任务，待确认回收后重试。"
		} else {
			action += "失败实例仍占用磁盘配额，请等待回收；如持续受阻，请联系管理员核对。"
		}
	}
	err := admissionCapacityError(code, scope, "disk_bytes", label, "bytes", used, requested, limit, action)
	details := err.Details.(platform.Row)
	details["active_bytes"] = strconv.FormatUint(used-min(used, failed), 10)
	details["failed_awaiting_reclaim_bytes"] = strconv.FormatUint(failed, 10)
	if failed > 0 && actor.ID != 0 && (actor.Role == "admin" || actor.ID == owner) {
		if scope != "user_quota" && actor.Role != "admin" {
			reservations = reservations.Where("user_id=?", actor.ID)
		}
		instances, queryErr := platform.DiskQuotaInstances(reservations)
		if queryErr != nil {
			return queryErr
		}
		if len(instances) > 0 {
			details["instances"] = instances
		}
	}
	return err
}
