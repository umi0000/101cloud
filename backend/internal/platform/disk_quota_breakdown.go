package platform

import (
	"strconv"

	"gorm.io/gorm"
)

const failedDiskQuotaInstance = "(creation_failed_at IS NOT NULL OR provisioning_state='failed')"

// FailedDiskQuotaSum splits the existing disk reservation total. The input
// query must already exclude deleted rows and proven-released reservations.
const FailedDiskQuotaSum = "COALESCE(SUM(CASE WHEN " + failedDiskQuotaInstance + " THEN disk_bytes ELSE 0 END),0) AS failed_disk_bytes"

// DiskQuotaReservations is the set of instances that still consume disk
// quota. A failed state or a missing UUID alone is not proof of release.
func DiskQuotaReservations(db *gorm.DB) *gorm.DB {
	return db.Table("instances").Where("deleted_at IS NULL AND NOT (provisioning_state='failed' AND incus_uuid IS NULL AND COALESCE(JSON_EXTRACT(incus_config_snapshot,'$.creation_reservations_released') = true, 0))")
}

// DiskQuotaAmounts describes reserved capacity, not measured on-disk bytes.
// Byte counts are strings to preserve precision over JSON.
func DiskQuotaAmounts(used, failed, limit uint64) Row {
	return Row{
		"used_bytes":                    strconv.FormatUint(used, 10),
		"active_bytes":                  strconv.FormatUint(used-min(failed, used), 10),
		"failed_awaiting_reclaim_bytes": strconv.FormatUint(failed, 10),
		"limit_bytes":                   strconv.FormatUint(limit, 10),
		"available_bytes":               strconv.FormatUint(limit-min(used, limit), 10),
	}
}

type FailedDiskQuotaInstance struct {
	ID        string `gorm:"column:instance_id" json:"instance_id"`
	Name      string `gorm:"column:name" json:"name"`
	DiskBytes string `gorm:"column:disk_bytes" json:"disk_bytes"`
}

// DiskQuotaInstances lists only failed reservations in an already-authorized
// scope. Shared-node callers must narrow the scope to the viewer's own rows
// unless the viewer is an administrator.
func DiskQuotaInstances(reservations *gorm.DB) ([]FailedDiskQuotaInstance, error) {
	var instances []FailedDiskQuotaInstance
	err := reservations.Select("id AS instance_id, logical_name AS name, disk_bytes").Where(failedDiskQuotaInstance).Order("id").Find(&instances).Error
	return instances, err
}

type diskQuotaActorKey struct{}

// DiskQuotaActor is the authenticated actor of the current API mutation, if
// any. A worker or non-request caller must not disclose per-instance details.
func DiskQuotaActor(db *gorm.DB) User {
	actor, _ := db.Statement.Context.Value(diskQuotaActorKey{}).(User)
	return actor
}
