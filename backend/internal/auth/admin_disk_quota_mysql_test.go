package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"101cloud/backend/internal/platform"
	"github.com/gin-gonic/gin"
)

func TestMySQLAdminLimitsDiskQuota(t *testing.T) {
	db := isolatedMySQL(t, t.Context()).Begin()
	if db.Error != nil {
		t.Fatal(db.Error)
	}
	t.Cleanup(func() { db.Rollback() })
	for _, stmt := range []string{
		`CREATE TEMPORARY TABLE users (id BIGINT PRIMARY KEY)`,
		`CREATE TEMPORARY TABLE user_limits (id BIGINT PRIMARY KEY,user_id BIGINT,revision BIGINT,max_disk_bytes BIGINT)`,
		`CREATE TEMPORARY TABLE instances (id BIGINT PRIMARY KEY,user_id BIGINT,logical_name VARCHAR(128),disk_bytes BIGINT,provisioning_state VARCHAR(24),incus_uuid VARCHAR(40),incus_config_snapshot JSON,creation_failed_at DATETIME(6),deleted_at DATETIME(6))`,
		`INSERT INTO users VALUES(1)`,
		`INSERT INTO user_limits VALUES(12,1,3,90)`,
		`INSERT INTO instances VALUES(1,1,'ordinary',10,'ready',NULL,NULL,NULL,NULL),
			(2,1,'failed',100,'failed',NULL,NULL,NOW(6),NULL),
			(3,2,'neighbor',25,'failed',NULL,NULL,NOW(6),NULL)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	a := platform.New(db, platform.Config{})
	for _, role := range []string{"admin", "user"} {
		router := gin.New()
		admin := router.Group("/admin", func(c *gin.Context) { c.Set("user", platform.User{ID: 1, Role: role}); c.Next() }, platform.Admin())
		registerAdmin(a, admin)
		out := httptest.NewRecorder()
		router.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/admin/users/1/limits", nil))
		if role == "user" {
			if out.Code != 403 {
				t.Fatalf("member obtained administrative quota: %d %s", out.Code, out.Body)
			}
			continue
		}
		var payload struct {
			Data struct {
				DiskQuota struct {
					Used      string `json:"used_bytes"`
					Active    string `json:"active_bytes"`
					Failed    string `json:"failed_awaiting_reclaim_bytes"`
					Available string `json:"available_bytes"`
					Limit     string `json:"limit_bytes"`
					Instances []platform.FailedDiskQuotaInstance
				} `json:"disk_quota"`
			}
		}
		if err := json.Unmarshal(out.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		d := payload.Data.DiskQuota
		if out.Code != 200 || out.Header().Get("ETag") != `"rev-3"` || d.Used != "110" || d.Active != "10" || d.Failed != "100" || d.Available != "0" || d.Limit != "90" || len(d.Instances) != 1 || d.Instances[0].ID != "2" {
			t.Fatalf("incorrect admin quota: %d %s", out.Code, out.Body)
		}
	}
}
