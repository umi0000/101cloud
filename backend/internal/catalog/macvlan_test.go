package catalog

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"101cloud/backend/internal/platform"
	"github.com/gin-gonic/gin"
)

func macvlanInventory() []any {
	return []any{
		platform.Row{"name": "enp14s0", "up": true},
		platform.Row{"name": "macvlan0", "up": true, "macvlan_parent": "enp14s0", "macvlan_mode": "bridge", "addresses": []any{
			platform.Row{"address": "192.168.1.99", "prefix_length": 24},
			platform.Row{"address": "172.24.101.1", "prefix_length": 16},
		}},
	}
}

func TestMacvlanInterface(t *testing.T) {
	start, end := netip.MustParseAddr("172.24.101.10"), netip.MustParseAddr("172.24.101.254")
	b := platform.Row{"parent_interface": "enp14s0"}
	for _, host := range []string{"", "macvlan0"} {
		b["host_interface"] = host
		for _, tt := range []struct {
			field string
			value any
		}{{"", nil}, {"up", false}, {"macvlan_mode", "private"}, {"macvlan_parent", "eno1"}, {"addresses", []any{platform.Row{"address": "172.24.101.1", "prefix_length": 28}}}} {
			links := macvlanInventory()
			if tt.field != "" {
				networkMap(links[1])[tt.field] = tt.value
			}
			got, err := macvlanInterface(links, b, start, end)
			if tt.field == "" && (err != nil || got != "macvlan0") || tt.field != "" && err == nil {
				t.Fatalf("host=%s field=%s: %s %v", host, tt.field, got, err)
			}
		}
	}
	links := macvlanInventory()
	other := networkMap(macvlanInventory()[1])
	other["name"] = "macvlan1"
	links = append(links, other)
	if got, err := macvlanInterface(links, b, start, end); err != nil || got != "macvlan0" {
		t.Fatal(got, err)
	}
	delete(b, "host_interface")
	if _, err := macvlanInterface(links, b, start, end); err == nil {
		t.Fatal("ambiguous auto-selection")
	}
}

func TestMySQLMacvlanBinding(t *testing.T) {
	var preset platform.Row
	writes := 0
	f := newImageJobFixture(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/agent/v1/resources" {
			_ = json.NewEncoder(w).Encode(platform.Row{"network_interfaces": macvlanInventory()})
			return
		}
		if req.URL.Query().Get("project") != "default" {
			t.Errorf("missing project %s", req.URL)
		}
		switch {
		case req.Method == "GET" && req.URL.Path == "/1.0/networks":
			rows := []any{platform.Row{"name": "enp14s0", "type": "physical", "managed": false}}
			if preset != nil {
				rows = append(rows, preset)
			}
			_ = json.NewEncoder(w).Encode(platform.Row{"metadata": rows})
		case req.Method == "POST" && req.URL.Path == "/1.0/networks":
			writes++
			if err := json.NewDecoder(req.Body).Decode(&preset); err != nil {
				t.Error(err)
			}
			cfg := networkMap(preset["config"])
			if preset["name"] != "cloud-lan" || preset["type"] != "macvlan" || cfg["parent"] != "enp14s0" || len(cfg) != 3 {
				t.Errorf("wrong network: %v", preset)
			}
			preset["managed"] = true
			preset["status"] = "Created"
			// Native operation applied, response lost. Observe rather than replay.
			w.WriteHeader(502)
		case req.Method == "GET" && req.URL.Path == "/1.0/networks/cloud-lan":
			_ = json.NewEncoder(w).Encode(platform.Row{"metadata": preset})
		default:
			t.Errorf("unexpected native request %s %s", req.Method, req.URL)
		}
	})
	f.selection("", false)
	if err := f.db.Exec(`INSERT INTO network_pools(id,name,address_family,network_address,prefix_length,range_start,range_end,dns_servers,status) VALUES(1,'new',4,INET6_ATON('172.24.0.0'),16,INET6_ATON('172.24.101.10'),INET6_ATON('172.24.101.254'),JSON_ARRAY(),'active')`).Error; err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.Use(platform.RequestMiddleware())
	admin := r.Group("/admin", func(c *gin.Context) { c.Set("user", platform.User{ID: 1, Role: "admin"}); c.Next() }, platform.Admin(), f.a.Mutations())
	registerNetworks(f.a, r.Group("/member"), admin)
	call := func(method, suffix, body, key string, rev, status int) platform.Row {
		t.Helper()
		req := httptest.NewRequest(method, "/admin/node-network-bindings"+suffix, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		if rev > 0 {
			req.Header.Set("If-Match", fmt.Sprintf(`"rev-%d"`, rev))
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, suffix, w.Code, w.Body.String())
		}
		return networkMap(object(w.Body.String())["data"])
	}
	base := `{"node_id":"1","pool_id":"1","mode":"macvlan","parent_interface":"enp14s0","project_name":"default"`
	call("POST", "", base+`,"host_interface":"enp14s0"}`, "same", 0, 422)
	call("POST", "", base+`,"incus_network_name":"cloud-lan"}`, "implicit", 0, 422)
	call("POST", "", base+`,"create_incus_network":true,"incus_network_name":"macvlan0","host_interface":"macvlan0"}`, "conflict", 0, 422)
	direct := call("POST", "", base+`}`, "direct", 0, 201)
	if direct["create_task_id"] != nil {
		t.Fatal("direct binding enqueued network creation")
	}
	id := "/" + platform.Text(direct["id"])
	call("PATCH", id, `{"status":"active"}`, "activate", 1, 200)
	edit := call("PATCH", id, `{"host_interface":"macvlan0"}`, "edit", 2, 200)
	if edit["status"] != "active" || edit["host_interface"] != "macvlan0" || edit["validation_status"] != "pending" {
		t.Fatalf("unexpected edit: %v", edit)
	}
	call("PATCH", id, `{"host_interface":""}`, "stale", 2, 412)
	call("PATCH", id, `{"host_interface":""}`, "clear", 3, 200)
	pool, err := platform.Get(f.db, "network_pools", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	result, err := networkInspect(f.ctx, f.a, 1, edit, pool)
	if err != nil || result["host_interface"] != "macvlan0" {
		t.Fatalf("no Incus child or gateway required: %v %v", result, err)
	}
	call("DELETE", id, `{}`, "remove-direct", 4, 204)
	body := base + `,"host_interface":"macvlan0","create_incus_network":true,"incus_network_name":"cloud-lan"}`
	managed := call("POST", "", body, "managed", 0, 201)
	task := platform.Uint(managed["create_task_id"])
	id = "/" + platform.Text(managed["id"])
	if task == 0 || platform.Uint(call("POST", "", body, "managed", 0, 201)["create_task_id"]) != task {
		t.Fatal("invalid creation task replay")
	}
	call("PATCH", id, `{"status":"active"}`, "too-early", 1, 409)
	call("DELETE", id, `{}`, "in-use", 1, 409)
	j := platform.Job{ID: task, NodeID: 1, UserID: 1, Type: macvlanCreateTask, LeaseGeneration: 1, Parameters: []byte(jsonString(platform.Row{"binding_id": managed["id"]}))}
	if err = f.db.Table("tasks").Where("id=?", task).Updates(platform.Row{"status": "running", "lease_generation": 1, "lease_owner": "test", "lease_until": f.a.Time().Add(time.Minute), "started_at": f.a.Time()}).Error; err != nil {
		t.Fatal(err)
	}
	if err = createMacvlan(f.ctx, f.a, j); err != nil {
		t.Fatal(err)
	}
	if err = createMacvlan(f.ctx, f.a, j); err == nil || writes != 1 {
		t.Fatal("same name network was adopted or recreated")
	}
	if err = f.db.Exec(`UPDATE tasks SET status='succeeded',finished_at=NOW(6),lease_owner=NULL,lease_until=NULL WHERE id=?`, task).Error; err != nil {
		t.Fatal(err)
	}
	call("PATCH", id, `{"status":"active"}`, "ready", 1, 200)
	if _, err = networkInspect(f.ctx, f.a, 1, managed, pool); err != nil {
		t.Fatal(err)
	}
	networkMap(preset["config"])["user.101cloud.task_id"] = "stale"
	if err = observeMacvlan(f.ctx, f.a, j, task); err == nil {
		t.Fatal("adopted a foreign network")
	}
	call("DELETE", id, `{}`, "remove-managed", 2, 204)
}
