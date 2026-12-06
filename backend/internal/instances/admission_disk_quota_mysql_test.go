package instances

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"101cloud/backend/internal/platform"
	"github.com/gin-gonic/gin"
)

func TestMySQLAdmissionDiskQuotaBreakdownPrivacy(t *testing.T) {
	db, a := admissionMySQLFixture(t)
	for _, statement := range []string{
		`ALTER TABLE instances ADD logical_name VARCHAR(128), ADD creation_failed_at DATETIME(6)`,
		`UPDATE instances SET logical_name='owner-retired',creation_failed_at=NOW(6),provisioning_state='unknown' WHERE id=1`,
		`INSERT INTO instances VALUES(3,2,1,'custom','deleted','error','failed','tracked',NULL,1,1,3,NULL,1,'neighbor-failed',NULL),
			(4,2,1,'elastic','deleted','error','failed',NULL,NULL,1,1,2,NULL,1,'elastic-neighbor-failed',NULL),
			(5,1,1,'custom','stopped','stopped','ready',NULL,NULL,1,1,5,NULL,1,'ordinary',NULL),
			(6,1,1,'custom','deleted','deleted','failed',NULL,NULL,1,1,7,NOW(6),1,'reclaimed',NOW(6))`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	candidate := platform.Row{"id": uint64(5), "user_id": uint64(1), "node_id": uint64(1), "product_type": "custom", "vcpus": uint64(1), "memory_bytes": uint64(1), "disk_bytes": uint64(15)}
	for _, tc := range []struct {
		name, code, used, limit, failed string
		actor                           platform.User
		ids                             []string
	}{
		{"owner quota", "quota_exceeded", "4", "18", "4", platform.User{ID: 1, Role: "user"}, []string{"1"}},
		{"owner on shared node", "node_capacity_unavailable", "9", "20", "9", platform.User{ID: 1, Role: "user"}, []string{"1"}},
		{"administrator on shared node", "node_capacity_unavailable", "9", "20", "9", platform.User{ID: 2, Role: "admin"}, []string{"1", "3", "4"}},
		{"administrator on resident disk", "resident_capacity_unavailable", "7", "20", "7", platform.User{ID: 2, Role: "admin"}, []string{"1", "3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quotaLimit, nodeLimit := 20, 20
			if tc.code == "quota_exceeded" {
				quotaLimit = 18
			}
			if tc.code == "resident_capacity_unavailable" {
				nodeLimit = 30
			}
			if err := db.Exec("UPDATE user_limits SET max_disk_bytes=?", quotaLimit).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("UPDATE nodes SET allocatable_disk_bytes=?", nodeLimit).Error; err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			router.Use(func(c *gin.Context) { c.Set("user", tc.actor); c.Next() }, a.Mutations())
			router.PATCH("/admission", platform.Handle(func(c *gin.Context) (any, error) {
				return nil, reserveExisting(c.Request.Context(), a, platform.DB(c, a), candidate, nil)
			}))
			res := httptest.NewRecorder()
			router.ServeHTTP(res, httptest.NewRequest(http.MethodPatch, "/admission", strings.NewReader("{}")))
			var payload struct {
				Error struct {
					Code    string
					Details struct {
						Used      string
						Limit     string
						Active    string `json:"active_bytes"`
						Failed    string `json:"failed_awaiting_reclaim_bytes"`
						Instances []platform.FailedDiskQuotaInstance
					}
				}
			}
			if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			d := payload.Error.Details
			if res.Code != 409 || payload.Error.Code != tc.code || d.Used != tc.used || d.Limit != tc.limit || d.Active != "0" || d.Failed != tc.failed {
				t.Fatalf("unexpected admission rejection: %d %s", res.Code, res.Body)
			}
			var ids []string
			for _, item := range d.Instances {
				ids = append(ids, item.ID)
			}
			if !reflect.DeepEqual(ids, tc.ids) || d.Instances[0].Name != "owner-retired" || d.Instances[0].DiskBytes != "4" {
				t.Fatalf("incorrect visibility: %#v", d.Instances)
			}
		})
	}
}
