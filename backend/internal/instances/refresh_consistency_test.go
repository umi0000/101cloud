package instances

import (
	"testing"

	"101cloud/backend/internal/platform"
)

func TestRefreshResourcesMatch(t *testing.T) {
	r := platform.Row{"vcpus": uint64(2), "memory_bytes": uint64(2 << 30), "disk_bytes": uint64(20 << 30), "storage_pool": "default"}
	for _, tc := range []struct {
		name, field, value string
		disk, want         bool
	}{
		{name: "native size units", want: true},
		{name: "CPU changed", field: "limits.cpu", value: "3"},
		{name: "RAM changed", field: "limits.memory", value: "1GiB"},
		{name: "disk changed", disk: true, field: "size", value: "19GiB"},
		{name: "non-root disk", disk: true, field: "path", value: "/data"},
		{name: "pool changed", disk: true, field: "pool", value: "other"},
		{name: "different disk source", disk: true, field: "source", value: "other-volume"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := platform.Row{"limits.cpu": "2", "limits.memory": "2GiB"}
			root := platform.Row{"type": "disk", "path": "/", "size": "20GiB", "pool": "default"}
			if tc.disk {
				root[tc.field] = tc.value
			} else if tc.field != "" {
				cfg[tc.field] = tc.value
			}
			native := platform.Row{"expanded_config": cfg, "expanded_devices": platform.Row{"root": root}}
			if got := refreshResourcesMatch(r, native); got != tc.want {
				t.Fatalf("native resources match = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRefreshGPUAllocations(t *testing.T) {
	for _, tc := range []struct {
		name, actual, status string
		configured, want     bool
	}{
		{"matching configured UUID", "GPU-a", "active", true, true},
		{"same count wrong physical card", "GPU-b", "active", true, false},
		{"unconfigured active row", "GPU-a", "active", false, false},
		{"incomplete release", "GPU-a", "releasing", true, false},
		{"no native device with unresolved reservation", "", "reserved", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var actual []string
			if tc.actual != "" {
				actual = []string{tc.actual}
			}
			allocations := []platform.Row{{"id": uint64(9), "uuid": "GPU-a", "status": tc.status, "configured": tc.configured}}
			ids, ok := refreshGPUAllocations(actual, allocations)
			if ok != tc.want || (ok && !ids[9]) {
				t.Fatalf("GPU allocation match = %v (%v), want %v", ok, ids, tc.want)
			}
		})
	}
}

func TestRefreshBillingSessionsMatch(t *testing.T) {
	r := platform.Row{"billing_mode": "credit", "vcpus": uint64(2), "memory_bytes": uint64(2 << 30), "disk_bytes": uint64(20 << 30)}
	gpuIDs := map[uint64]bool{9: true, 10: true}
	const quantities = `{"vcpus":2,"memory_bytes":"2147483648","disk_bytes":"21474836480"}`
	for _, tc := range []struct {
		name, state   string
		storage, want bool
		change        func([]platform.Row) []platform.Row
	}{
		{"all running sessions", "running", true, true, nil},
		{"free storage needs no session", "running", false, true, func(s []platform.Row) []platform.Row { return s[1:] }},
		{"running-only storage requires session", "running", true, false, func(s []platform.Row) []platform.Row { return s[1:] }},
		{"unexpected free storage session", "running", false, false, nil},
		{"missing running GPU session", "running", true, false, func(s []platform.Row) []platform.Row { return s[:3] }},
		{"stale GPU session after rebind", "running", true, false, func(s []platform.Row) []platform.Row { s[3]["gpu_allocation_id"] = uint64(11); return s }},
		{"stale compute quantities", "running", true, false, func(s []platform.Row) []platform.Row {
			s[1]["config_snapshot"] = `{"vcpus":1,"memory_bytes":"2147483648"}`
			return s
		}},
		{"running cannot rely on held compute", "running", true, false, func(s []platform.Row) []platform.Row { s[1]["metering_state"] = "held"; return s }},
		{"stopped cannot keep metering", "stopped", true, false, nil},
		{"stopped can retain held GPU reservation", "stopped", true, true, func(s []platform.Row) []platform.Row { s[3]["metering_state"] = "held"; return s[3:] }},
		{"stopped needs no sessions", "stopped", true, true, func([]platform.Row) []platform.Row { return nil }},
		{"exempt session cannot stand in for credit session", "running", true, false, func(s []platform.Row) []platform.Row { s[1]["billing_mode"] = "admin_exempt"; return s }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessions := []platform.Row{
				{"charge_kind": "storage", "config_snapshot": quantities},
				{"charge_kind": "base_compute", "config_snapshot": quantities},
				{"charge_kind": "gpu", "gpu_allocation_id": uint64(9)},
				{"charge_kind": "gpu", "gpu_allocation_id": uint64(10)},
			}
			for _, s := range sessions {
				s["metering_state"], s["billing_mode"] = "running", "credit"
			}
			if tc.change != nil {
				sessions = tc.change(sessions)
			}
			if got := refreshBillingSessionsMatch(r, tc.state, tc.storage, gpuIDs, sessions); got != tc.want {
				t.Fatalf("billing sessions match = %v, want %v", got, tc.want)
			}
		})
	}
}
