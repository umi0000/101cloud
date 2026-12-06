package instances

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"101cloud/backend/internal/platform"
	"github.com/gin-gonic/gin"
)

func TestMySQLInstanceStateRefresh(t *testing.T) {
	for _, scenario := range []string{"owner", "other owner", "admin", "periodic", "wrong identity", "running operation", "billing mismatch"} {
		t.Run(scenario, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected native mutation: %s %s", r.Method, r.URL)
					w.WriteHeader(500)
					return
				}
				var data any
				switch r.URL.Path {
				case "/1.0/operations":
					data = platform.Row{}
				case "/1.0/operations/stop":
					data = platform.Row{"status_code": 103}
				case "/1.0/instances/test-pending":
					uuid := "target-uuid"
					if scenario == "wrong identity" {
						uuid = "different"
					}
					state := "Stopped"
					if scenario == "billing mismatch" {
						state = "Running"
					}
					data = platform.Row{"name": "test-pending", "status": state, "expanded_config": platform.Row{"volatile.uuid": uuid, "user.101cloud.instance_id": "15", "limits.cpu": "1", "limits.memory": "1GiB"}, "expanded_devices": platform.Row{"root": platform.Row{"type": "disk", "path": "/", "pool": "default", "size": "20GiB"}}}
				default:
					t.Errorf("unexpected request: %s", r.URL)
					w.WriteHeader(500)
					return
				}
				_ = json.NewEncoder(w).Encode(platform.Row{"metadata": data})
			})
			db, a, job, _, _ := creationCleanupDB(t, handler)
			for _, sql := range []string{
				`UPDATE instances SET incus_uuid='target-uuid',provisioning_state='unknown',billing_mode='credit',incus_config_snapshot='{"creation_delivered":true}' WHERE id=15`,
				`UPDATE tasks SET status='cancelled',task_type='instance.resize',error_code='task_force_stopped',is_instance_mutation=0 WHERE id=43`,
				`DELETE FROM usage_sessions`, `DELETE FROM gpu_allocations`,
			} {
				if err := db.Exec(sql).Error; err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "running operation" {
				if err := db.Table("task_steps").Create(platform.Row{"task_id": job.ID, "step_key": "state.stop", "attempt": 1, "status": "unknown", "operation_id": "/1.0/operations/stop?project=default"}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "periodic" {
				if err := pollInstanceStateRefresh(t.Context(), a); err != nil {
					t.Fatal(err)
				}
			} else {
				router := gin.New()
				user := router.Group("/api/v1", func(c *gin.Context) {
					actor := platform.User{ID: 2, Role: "user"}
					if scenario == "other owner" {
						actor.ID = 3
					}
					if scenario == "admin" {
						actor.ID = 3
						actor.Role = "admin"
					}
					c.Set("user", actor)
					c.Next()
				})
				Register(a, user, user.Group("/admin", platform.Admin()))
				path := "/api/v1/instances/15/refresh-state"
				if scenario == "admin" {
					path = "/api/v1/admin/instances/15/refresh-state"
				}
				res := httptest.NewRecorder()
				router.ServeHTTP(res, httptest.NewRequest(http.MethodPost, path, http.NoBody))
				want := http.StatusOK
				if scenario == "other owner" {
					want = http.StatusNotFound
				}
				if res.Code != want {
					t.Fatalf("refresh HTTP %d: %s", res.Code, res.Body)
				}
			}
			current, err := platform.Get(db, "instances", 15, false)
			if err != nil {
				t.Fatal(err)
			}
			wantState, wantProvision := "stopped", "ready"
			switch scenario {
			case "other owner", "wrong identity":
				wantState, wantProvision = "pending", "unknown"
			case "running operation":
				wantProvision = "unknown"
			case "billing mismatch":
				wantState, wantProvision = "running", "unknown"
			}
			if current["observed_state"] != wantState || current["provisioning_state"] != wantProvision || current["desired_state"] != "running" {
				t.Fatalf("unexpected state: %+v", current)
			}
			task, err := platform.Get(db, "tasks", job.ID, false)
			if err != nil || task["status"] != "cancelled" {
				t.Fatalf("old task changed: %+v %v", task, err)
			}
		})
	}
}
