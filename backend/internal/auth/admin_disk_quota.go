package auth

import (
	"101cloud/backend/internal/platform"
	"gorm.io/gorm"
)

func adminDiskQuotaBreakdown(db *gorm.DB, userID, limit uint64) (platform.Row, error) {
	var usage platform.Row
	if err := platform.DiskQuotaReservations(db).Where("user_id=?", userID).
		Select("COALESCE(SUM(disk_bytes),0) AS disk_bytes," + platform.FailedDiskQuotaSum).Scan(&usage).Error; err != nil {
		return nil, err
	}
	failed := platform.Uint(usage["failed_disk_bytes"])
	out := platform.DiskQuotaAmounts(platform.Uint(usage["disk_bytes"]), failed, limit)
	if failed > 0 {
		instances, err := platform.DiskQuotaInstances(platform.DiskQuotaReservations(db).Where("user_id=?", userID))
		if err != nil {
			return nil, err
		}
		out["instances"] = instances
	}
	return out, nil
}
