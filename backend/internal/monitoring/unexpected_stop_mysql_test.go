package monitoring

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"101cloud/backend/internal/billing"
	"101cloud/backend/internal/platform"
	"github.com/gin-gonic/gin"
	driver "github.com/go-sql-driver/mysql"
)

func unexpectedStopApp(t *testing.T) *platform.App {
	t.Helper()
	dsn := os.Getenv("CLOUD_TEST_MYSQL_ADMIN_DSN")
	if dsn == "" {
		t.Skip("set CLOUD_TEST_MYSQL_ADMIN_DSN for isolated unexpected stop regressions")
	}
	cfg, err := driver.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBName = ""
	owner, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close() })
	var nonce [8]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	cfg.DBName = "ci_unexpected_stop_" + hex.EncodeToString(nonce[:])
	if _, err = owner.Exec("CREATE DATABASE `" + cfg.DBName + "`"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := owner.Exec("DROP DATABASE `" + cfg.DBName + "`"); err != nil {
			t.Error(err)
		}
	})
	db, err := platform.OpenDB(platform.Config{DSN: cfg.FormatDSN()})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	for table, columns := range map[string]string{
		"instances":               "id BIGINT PRIMARY KEY,user_id BIGINT NOT NULL,node_id BIGINT NOT NULL,incus_uuid CHAR(36) NOT NULL,project_name VARCHAR(63) NOT NULL,desired_state VARCHAR(24) NOT NULL,observed_state VARCHAR(24) NOT NULL,observed_at DATETIME(6),provisioning_state VARCHAR(24) NOT NULL,creation_failed_at DATETIME(6),deleted_at DATETIME(6),idle_since DATETIME(6),revision INT NOT NULL DEFAULT 1, UNIQUE(node_id,incus_uuid)",
		"node_metric_cursors":     "node_id BIGINT,project_scope VARCHAR(63),agent_boot_id BINARY(16),last_sequence BIGINT,last_ingested_at DATETIME(6),last_sampled_at DATETIME(6),PRIMARY KEY(node_id,project_scope)",
		"node_gpus":               "id BIGINT PRIMARY KEY,node_id BIGINT,uuid VARCHAR(128),model VARCHAR(255),memory_mib INT",
		"metric_rollup_progress":  "node_id BIGINT,bucket_seconds INT,through_at DATETIME(6),updated_at DATETIME(6),PRIMARY KEY(node_id,bucket_seconds)",
		"metric_gpu_idle_windows": "instance_id BIGINT,gpu_uuid VARCHAR(128),idle_since DATETIME(6),PRIMARY KEY(instance_id,gpu_uuid)",
		"metric_gaps":             "id BIGINT AUTO_INCREMENT PRIMARY KEY,node_id BIGINT,project_scope VARCHAR(63),from_at DATETIME(6),to_at DATETIME(6),reason VARCHAR(24),created_at DATETIME(6),updated_at DATETIME(6)",
		"instance_metric_samples": "id BIGINT AUTO_INCREMENT PRIMARY KEY,node_id BIGINT,instance_id BIGINT,agent_boot_id BINARY(16),sample_sequence BIGINT,instance_uuid CHAR(36),instance_state VARCHAR(24),sampled_at DATETIME(6),window_start_at DATETIME(6),window_end_at DATETIME(6),window_seconds DECIMAL(20,6),gpu_state VARCHAR(24),collection_complete BOOLEAN,metrics_complete BOOLEAN,attribution_complete BOOLEAN,reference_scan_quality VARCHAR(16),quality_reasons JSON,memory_used_bytes BIGINT,memory_limit_bytes BIGINT,memory_peak_bytes BIGINT,cpu_usage_total_ns BIGINT,UNIQUE(node_id,agent_boot_id,sample_sequence,instance_id),KEY(instance_id,sampled_at,id)",
		"tasks":                   "id BIGINT AUTO_INCREMENT PRIMARY KEY,instance_id BIGINT,is_instance_mutation BOOLEAN,task_type VARCHAR(64),status VARCHAR(24),error_code VARCHAR(96),result_redacted JSON,created_at DATETIME(6),finished_at DATETIME(6),KEY(instance_id,created_at)",
		"audit_logs":              "id BIGINT AUTO_INCREMENT PRIMARY KEY,actor_user_id BIGINT,task_id BIGINT,event_type VARCHAR(96),resource_type VARCHAR(64),resource_id BIGINT,request_id VARBINARY(128),result VARCHAR(24),result_redacted JSON,occurred_at DATETIME(6),created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)",
		"notifications":           "id BIGINT AUTO_INCREMENT PRIMARY KEY,user_id BIGINT NOT NULL,type VARCHAR(64),related_type VARCHAR(32),related_id BIGINT,message TEXT,read_at DATETIME(6),revision BIGINT NOT NULL DEFAULT 1,created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)",
	} {
		if err := db.Exec("CREATE TABLE " + table + " (" + columns + ") ENGINE=InnoDB").Error; err != nil {
			t.Fatal(err)
		}
	}
	return platform.New(db, platform.Config{})
}

func TestMySQLUnexpectedStop(t *testing.T) {
	a := unexpectedStopApp(t)
	const node, instanceID, userID = 10, 20, 30
	const project = "guest-project"
	const uuid = "471cc6da-6f14-43f7-9290-b07185f46b16"
	boot := []byte("1234567890abcdef")
	policies := resourceMetricPolicies{Node: rollupPolicy{RawDays: 1, Seconds: 60, Interval: 5}}
	frame := func(seq uint64, at time.Time, state string) metricFrame {
		return metricFrame{Schema: 1, Boot: bootString(boot), Sequence: seq, At: at, Start: at.Add(-time.Second), End: at, Complete: true,
			Instances: []metricInstance{{Project: project, UUID: uuid, State: state}}}
	}
	seed := func(t *testing.T, changes platform.Row) {
		t.Helper()
		for _, table := range []string{"node_metric_cursors", "instance_metric_samples", "instances", "tasks", "audit_logs", "notifications", "metric_gaps"} {
			if err := a.DB.Exec("DELETE FROM " + table).Error; err != nil {
				t.Fatal(err)
			}
		}
		owner := platform.Row{"id": instanceID, "user_id": userID, "node_id": node, "incus_uuid": uuid, "project_name": project, "desired_state": "running", "observed_state": "unknown", "provisioning_state": "ready"}
		for k, v := range changes {
			owner[k] = v
		}
		if err := a.DB.Table("instances").Create(owner).Error; err != nil {
			t.Fatal(err)
		}
	}
	collect := func(t *testing.T, stale bool, frames ...metricFrame) error {
		t.Helper()
		var cp metricCheckpoint
		if err := a.DB.Table("node_metric_cursors").Where("node_id=?", node).Find(&cp).Error; err != nil {
			t.Fatal(err)
		}
		latest := frames[len(frames)-1]
		bytes, err := bootBytes(latest.Boot)
		if err != nil {
			t.Fatal(err)
		}
		batch := metricBatch{Schema: 1, Boot: latest.Boot, Newest: latest.Sequence, Next: latest.Sequence, Stale: stale, Samples: frames}
		return ingestMetricBatch(t.Context(), a, node, cp, batch, bytes, false, policies)
	}
	assertState := func(t *testing.T, desired, observed string) {
		t.Helper()
		var saved platform.Row
		if err := a.DB.Table("instances").Where("id=?", instanceID).Take(&saved).Error; err != nil {
			t.Fatal(err)
		}
		if platform.Text(saved["desired_state"]) != desired || platform.Text(saved["observed_state"]) != observed || platform.Uint(saved["revision"]) != 1 {
			t.Fatalf("wrong instance state or unrelated revision change: %+v", saved)
		}
	}
	count := func(t *testing.T, table string, want int64) {
		t.Helper()
		var actual int64
		if err := a.DB.Table(table).Count(&actual).Error; err != nil || actual != want {
			t.Fatalf("%s count=%d want=%d, err=%v", table, actual, want, err)
		}
	}

	t.Run("confirmed transition, replay and delivery", func(t *testing.T) {
		seed(t, nil)
		at := a.Time().Add(-10 * time.Second)
		running, stopped := frame(1, at, "Running"), frame(2, at.Add(time.Second), "Stopped")
		if err := collect(t, false, running, stopped); err != nil {
			t.Fatal(err)
		}
		assertState(t, "running", "stopped")
		if err := collect(t, false, running, stopped, frame(3, at.Add(2*time.Second), "stopped")); err != nil {
			t.Fatal(err)
		}
		count(t, "audit_logs", 1)
		count(t, "notifications", 1)
		count(t, "tasks", 0) // Observation must not enqueue a restart.

		var audit platform.Row
		if err := a.DB.Table("audit_logs").Take(&audit).Error; err != nil {
			t.Fatal(err)
		}
		var detail map[string]string
		if err := json.Unmarshal([]byte(platform.Text(audit["result_redacted"])), &detail); err != nil {
			t.Fatal(err)
		}
		if audit["actor_user_id"] != nil || audit["task_id"] != nil || !platform.Stamp(audit["occurred_at"]).Equal(stopped.At) || detail["node_id"] != "10" || detail["agent_boot_id"] != stopped.Boot || detail["sample_sequence"] != "2" || detail["desired_state"] != "running" || detail["previous_state"] != "running" || detail["observed_state"] != "stopped" {
			t.Fatalf("audit does not record the observed transition without attributing a cause: %+v, %+v", audit, detail)
		}

		router := gin.New()
		router.Use(func(c *gin.Context) {
			id, _ := strconv.ParseUint(c.GetHeader("Test-User-ID"), 10, 64)
			c.Set("user", platform.User{ID: id, Role: c.GetHeader("Test-Role")})
			c.Next()
		})
		user := router.Group("/api/v1")
		admin := router.Group("/api/v1/admin", platform.Admin())
		RegisterHistory(a, user, admin)
		billing.Register(a, user, admin)
		get := func(path, role string, id uint64, wantStatus int) []platform.Row {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil)
			req.Header.Set("Test-User-ID", strconv.FormatUint(id, 10))
			req.Header.Set("Test-Role", role)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			if response.Code != wantStatus {
				t.Fatalf("GET %s status=%d expected=%d: %s", path, response.Code, wantStatus, response.Body.String())
			}
			if wantStatus != http.StatusOK {
				return nil
			}
			var page struct {
				Data struct{ Items []platform.Row }
			}
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			return page.Data.Items
		}
		path := "/admin/audit-logs?instance_id=20"
		items := get(path, "admin", 1, http.StatusOK)
		if len(items) != 1 || items[0]["event_type"] != unexpectedStopEvent || items[0]["resource_type"] != "instance" || items[0]["resource_id"] != "20" || items[0]["actor_user_id"] != nil {
			t.Fatalf("administrator audit does not surface the stop: %+v", items)
		}
		get(path, "user", userID, http.StatusForbidden)
		path = "/notifications?unread_only=true&type=" + unexpectedStopNotification
		items = get(path, "user", userID, http.StatusOK)
		if len(items) != 1 || items[0]["related_type"] != "instance" || items[0]["related_id"] != "20" || !strings.Contains(platform.Text(items[0]["message"]), "#20") {
			t.Fatalf("owner notification is missing instance context: %+v", items)
		}
		if items := get(path, "user", userID+1, http.StatusOK); len(items) != 0 {
			t.Fatalf("another user received the owner's alert: %+v", items)
		}

		if err := collect(t, false, frame(4, at.Add(3*time.Second), "running"), frame(5, at.Add(4*time.Second), "stopped")); err != nil {
			t.Fatal(err)
		}
		count(t, "audit_logs", 2)
		count(t, "notifications", 2)
	})

	t.Run("incomplete stop followed by confirmed stop", func(t *testing.T) {
		seed(t, nil)
		at := a.Time().Add(-90 * time.Second)
		running := frame(1, at, "running")
		partial := frame(2, at.Add(71*time.Second), "stopped")
		partial.Complete = false
		confirmed := frame(3, at.Add(75*time.Second), "stopped")
		if err := collect(t, false, running, partial); err != nil {
			t.Fatal(err)
		}
		assertState(t, "running", "running")
		count(t, "audit_logs", 0)
		count(t, "notifications", 0)
		if err := collect(t, false, confirmed); err != nil {
			t.Fatal(err)
		}
		assertState(t, "running", "stopped")
		count(t, "notifications", 1)
		var audit platform.Row
		if err := a.DB.Table("audit_logs").Where("event_type=?", unexpectedStopEvent).Take(&audit).Error; err != nil {
			t.Fatal(err)
		}
		var detail map[string]string
		if err := json.Unmarshal([]byte(platform.Text(audit["result_redacted"])), &detail); err != nil {
			t.Fatal(err)
		}
		previous, err := time.Parse(time.RFC3339Nano, detail["previous_sampled_at"])
		if err != nil || !previous.Equal(running.At) || !platform.Stamp(audit["occurred_at"]).Equal(confirmed.At) || detail["sample_sequence"] != "3" {
			t.Fatalf("audit used the incomplete sample or claimed an exact stop time: %+v, %+v", audit, detail)
		}
	})

	for _, tc := range []struct {
		name         string
		changes      platform.Row
		mutate       func(*metricFrame, *metricFrame)
		task         platform.Row
		stale        bool
		wantObserved string
	}{
		{name: "ordinary stop", changes: platform.Row{"desired_state": "stopped"}},
		{name: "deletion", changes: platform.Row{"desired_state": "deleted", "provisioning_state": "deleting"}},
		{name: "initializing", changes: platform.Row{"provisioning_state": "initializing"}},
		{name: "failed creation", changes: platform.Row{"creation_failed_at": a.Time().Add(-time.Minute)}},
		{name: "restart in flight", task: platform.Row{"task_type": "instance.restart", "is_instance_mutation": true, "status": "running"}},
		{name: "unreconciled force stop", task: platform.Row{"task_type": "instance.restart", "is_instance_mutation": true, "status": "cancelled", "error_code": "task_force_stopped"}},
		{name: "recently completed resize", task: platform.Row{"task_type": "instance.resize", "is_instance_mutation": true, "status": "succeeded"}},
		{name: "credit control stop", task: platform.Row{"task_type": "instance.stop", "is_instance_mutation": false, "status": "queued"}},
		{name: "active reconciliation", task: platform.Row{"task_type": "instance.reconcile", "is_instance_mutation": false, "status": "running"}},
		{name: "stale envelope", stale: true},
		{name: "first observation already stopped", mutate: func(before, _ *metricFrame) { before.Instances = nil }},
		{name: "different identity", mutate: func(before, _ *metricFrame) { before.Instances[0].UUID = "471cc6da-6f14-43f7-9290-b07185f46b17" }},
		{name: "incomplete prior", mutate: func(before, _ *metricFrame) { before.Complete = false }},
		{name: "incomplete stop", mutate: func(_, after *metricFrame) { after.Complete = false }, wantObserved: "running"},
		{name: "transient restart", mutate: func(_, after *metricFrame) { after.Instances[0].State = "restarting" }, wantObserved: "running"},
		{name: "future stop", mutate: func(_, after *metricFrame) {
			after.At = after.At.Add(time.Minute)
			after.Start, after.End = after.At, after.At
		}, wantObserved: "running"},
		{name: "out-of-order stop", mutate: func(before, after *metricFrame) {
			after.At, after.Start, after.End = before.At, before.Start, before.End
		}, wantObserved: "running"},
		{name: "expired prior", mutate: func(before, _ *metricFrame) {
			before.At = before.At.Add(-3 * time.Minute)
			before.Start, before.End = before.At, before.At
		}},
		{name: "expired stop", mutate: func(before, after *metricFrame) {
			for _, f := range []*metricFrame{before, after} {
				f.At = f.At.Add(-3 * time.Minute)
				f.Start, f.End = f.At, f.At
			}
		}},
		{name: "new agent boot", mutate: func(_, after *metricFrame) { after.Boot, after.Sequence = bootString([]byte("fedcba0987654321")), 1 }},
		{name: "missing sample sequence", mutate: func(_, after *metricFrame) { after.Sequence++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seed(t, tc.changes)
			at := a.Time().Add(-10 * time.Second)
			before, after := frame(1, at, "running"), frame(2, at.Add(time.Second), "stopped")
			if tc.mutate != nil {
				tc.mutate(&before, &after)
			}
			if tc.task != nil {
				tc.task["instance_id"], tc.task["created_at"] = instanceID, at.Add(time.Millisecond)
				if tc.task["status"] == "succeeded" || tc.task["status"] == "cancelled" {
					tc.task["finished_at"] = at.Add(2 * time.Second)
				}
				if tc.task["status"] == "cancelled" {
					tc.task["created_at"], tc.task["finished_at"] = at.Add(-time.Minute), at.Add(-time.Second)
				}
				if err := a.DB.Table("tasks").Create(tc.task).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := collect(t, false, before); err != nil {
				t.Fatal(err)
			}
			if err := collect(t, tc.stale, after); err != nil {
				t.Fatal(err)
			}
			desired, observed := "running", tc.wantObserved
			if v, ok := tc.changes["desired_state"].(string); ok {
				desired = v
			}
			if observed == "" {
				observed = "stopped"
			}
			assertState(t, desired, observed)
			count(t, "audit_logs", 0)
			count(t, "notifications", 0)
		})
	}

	t.Run("notification insert failure rolls back transition", func(t *testing.T) {
		seed(t, nil)
		at := a.Time().Add(-10 * time.Second)
		if err := collect(t, false, frame(1, at, "running")); err != nil {
			t.Fatal(err)
		}
		if err := a.DB.Exec(`CREATE TRIGGER reject_stop_notice BEFORE INSERT ON notifications FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='stop notice failure'`).Error; err != nil {
			t.Fatal(err)
		}
		stopped := frame(2, at.Add(time.Second), "stopped")
		if err := collect(t, false, stopped); err == nil || !strings.Contains(err.Error(), "stop notice failure") {
			t.Fatalf("missing notification write error: %v", err)
		}
		assertState(t, "running", "running")
		count(t, "instance_metric_samples", 1)
		count(t, "audit_logs", 0)
		if err := a.DB.Exec("DROP TRIGGER reject_stop_notice").Error; err != nil {
			t.Fatal(err)
		}
		if err := collect(t, false, stopped); err != nil {
			t.Fatal(err)
		}
		assertState(t, "running", "stopped")
		count(t, "audit_logs", 1)
		count(t, "notifications", 1)
	})
}
