package instances

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"101cloud/backend/internal/platform"
)

func TestMySQLDeleteNetworkConfiguration(t *testing.T) {
	f := newPlanConfigurationFixture(t)
	remove := func(path, key, tag string, status int, reason string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/"+path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("If-Match", tag)
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		if w.Code != status || !strings.Contains(w.Body.String(), reason) || status == 204 && w.Body.Len() != 0 {
			t.Fatalf("DELETE %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	const binding, pool = "node-network-bindings/1", "network-pools/1"
	const tag = `"rev-1"`
	remove(binding, "", tag, 422, "validation_failed")
	remove(binding, "no-tag", "", 428, "precondition_required")
	remove(binding, "old", `"rev-2"`, 412, "revision_conflict")
	remove(binding, "plan", tag, 409, "套餐")
	remove(pool, "binding", tag, 409, "绑定")
	created := f.call(false, http.MethodPost, "/instances", f.createBody("1", "2.5"), 0, http.StatusAccepted, "")
	f.exec(`DELETE FROM plan_network_options WHERE network_option_id=1`)
	remove(binding, "reserved", tag, 409, "关联地址")
	f.exec(`UPDATE ip_addresses SET status='bound',bound_at=NOW(6) WHERE instance_id=?`, created["instance_id"])
	remove(binding, "bound", tag, 409, "关联地址")
	f.exec(`UPDATE ip_addresses SET status='available',instance_id=NULL,node_network_binding_id=NULL,node_id=NULL,reservation_task_id=NULL,reserved_at=NULL,reservation_expires_at=NULL,bound_at=NULL WHERE instance_id=?`, created["instance_id"])
	f.exec(`UPDATE tasks SET task_type='instance.network_migrate',status='succeeded',finished_at=NOW(6) WHERE id=?`, created["task_id"])
	f.exec(`UPDATE ip_addresses SET status='quarantined',reservation_task_id=? WHERE id=1`, created["task_id"])
	remove(binding, "rollback", tag, 409, "迁移保留")
	f.exec(`UPDATE ip_addresses SET status='available',reservation_task_id=NULL WHERE id=1`)
	f.exec(`UPDATE node_network_bindings SET status='disabled',validation_status='failed' WHERE id=1`)
	f.exec(`UPDATE tasks SET task_type='network.validate',parameters_redacted=JSON_OBJECT('binding_id',1),status='queued',finished_at=NULL WHERE id=?`, created["task_id"])
	remove(binding, "validating", tag, 409, "验证任务")
	f.exec(`UPDATE tasks SET status='failed',finished_at=NOW(6) WHERE id=?`, created["task_id"])
	remove(binding, "delete", tag, 204, "")
	remove(binding, "delete", tag, 204, "")
	remove(binding, "missing", tag, 404, "not_found")
	if f.count("ip_addresses") != 2 || f.count("network_pools") != 1 {
		t.Fatal("binding deletion removed address inventory")
	}
	for _, state := range []string{"quarantined", "conflict"} {
		f.exec(`UPDATE ip_addresses SET status=? WHERE id=1`, state)
		remove(pool, state, tag, 409, "pool_in_use")
		if f.count("ip_addresses") != 2 {
			t.Fatal("rejected deletion removed part of the inventory")
		}
	}
	f.exec(`UPDATE ip_addresses SET status='available' WHERE id=1`)
	remove(pool, "stale", `"rev-2"`, 412, "revision_conflict")
	remove(pool, "delete", tag, 204, "")
	remove(pool, "delete", tag, 204, "")
	if f.count("network_pools") != 0 || f.count("ip_addresses") != 0 || f.count("node_network_bindings") != 0 {
		t.Fatal("unused pool or inventory left behind")
	}
	if _, err := platform.Get(f.db, "tasks", platform.Uint(created["task_id"]), false); err != nil {
		t.Fatal("task history was lost")
	}
}
