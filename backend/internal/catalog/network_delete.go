package catalog

import (
	"net/http"

	"101cloud/backend/internal/platform"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// The admin mutation middleware owns the transaction, replay key and audit.
func deleteNetworkRecord(a *platform.App, table string, prepare func(*gorm.DB, platform.Row) error) platform.Endpoint {
	return func(c *gin.Context) (any, error) {
		if err := requiredBody(c); err != nil {
			return nil, err
		}
		r, err := networkGet(c, a, table, true)
		if err != nil {
			return nil, err
		}
		if err = platform.Revision(c, r); err != nil {
			return nil, err
		}
		db := platform.DB(c, a)
		if err = prepare(db, r); err != nil {
			return nil, err
		}
		res := db.Table(table).Where("id=? AND revision=?", r["id"], r["revision"]).Delete(&platform.Row{})
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected != 1 {
			return nil, platform.E(412, "revision_conflict", "配置已变化，请刷新后重试。")
		}
		platform.Reply(c, http.StatusNoContent, nil)
		return nil, nil
	}
}

func checkBindingDeletion(db *gorm.DB, binding platform.Row) error {
	id, pool, node := binding["id"], binding["network_pool_id"], binding["node_id"]
	if taskID := platform.Uint(binding["create_task_id"]); taskID != 0 {
		task, err := platform.Get(db, "tasks", taskID, true)
		if err != nil {
			return err
		}
		switch platform.Text(task["status"]) {
		case "succeeded", "failed":
		case "cancelled":
			result := networkMap(jsonValue(task["result_redacted"]))
			if platform.Bool(networkMap(result["force_stop"])["requires_reconciliation"]) && !macvlanConfirmed(task) {
				return conflict("请先核对已强停的托管网络创建任务。")
			}
		default:
			return conflict("托管网络创建任务未结束或结果待核对，不能删除绑定。")
		}
	}
	// Migration admission and handover lock both pools. A quarantined address
	// has no direct binding FK, but its task identifies the unique node/pool pair.
	if _, err := platform.Get(db, "network_pools", platform.Uint(pool), true); err != nil {
		return err
	}
	var used bool
	if err := db.Raw(`SELECT EXISTS(SELECT 1 FROM ip_addresses ip
		LEFT JOIN tasks t ON t.id=ip.reservation_task_id
		WHERE ip.network_pool_id=? AND (ip.node_network_binding_id=? OR
		(ip.status='quarantined' AND t.task_type='instance.network_migrate' AND t.node_id=?)))`, pool, id, node).Scan(&used).Error; err != nil {
		return err
	}
	if used {
		return conflict("该绑定仍有关联地址或迁移保留，请先核对实例和迁移批次。")
	}
	if err := db.Raw("SELECT EXISTS(SELECT 1 FROM plan_network_options WHERE network_option_id=?)", id).Scan(&used).Error; err != nil {
		return err
	}
	if used {
		return conflict("该绑定仍被套餐引用，请先在产品目录调整套餐网络。")
	}
	if err := db.Raw(`SELECT EXISTS(SELECT 1 FROM tasks WHERE node_id=? AND task_type='network.validate'
		AND status IN ('queued','running','waiting','unknown') AND parameters_redacted->>'$.binding_id'=?)`, node, platform.Text(id)).Scan(&used).Error; err != nil {
		return err
	}
	if used {
		return conflict("该绑定有未完成的验证任务，请先查看任务结果。")
	}
	return nil
}

func clearUnusedPool(db *gorm.DB, pool platform.Row) error {
	var used bool
	if err := db.Raw("SELECT EXISTS(SELECT 1 FROM node_network_bindings WHERE network_pool_id=?)", pool["id"]).Scan(&used).Error; err != nil {
		return err
	}
	if used {
		return platform.E(409, "pool_in_use", "请先删除该地址池的节点网络绑定，包括已停用的绑定。")
	}
	if err := db.Raw("SELECT EXISTS(SELECT 1 FROM ip_addresses WHERE network_pool_id=? AND status<>'available')", pool["id"]).Scan(&used).Error; err != nil {
		return err
	}
	if used {
		return platform.E(409, "pool_in_use", "地址池中仍有已分配、预留、冲突或隔离地址，不能删除。")
	}
	return db.Table("ip_addresses").Where("network_pool_id=? AND status='available'", pool["id"]).Delete(&platform.Row{}).Error
}
