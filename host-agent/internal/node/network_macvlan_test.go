package node

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestMacvlanLinksPreserveInterfaceOwnership(t *testing.T) {
	interfaces := []NetworkInterface{
		{Index: 2, Name: "enp14s0", Up: true},
		{Index: 5, Name: "macvlan0", Up: true,
			Addresses:     []NetworkAddress{{Address: "192.0.2.99"}, {Address: "172.24.101.1"}},
			DefaultRoutes: []DefaultRoute{{Gateway: "192.0.2.1"}}},
		{Index: 7, Name: "host-private"},
		{Index: 8, Name: "macvlan1"},
	}
	applyMacvlanLinks(interfaces, []byte(`[
		{"ifindex":5,"link":"enp14s0","ifname":"macvlan0","flags":["BROADCAST","MULTICAST","UP","LOWER_UP"],
		 "mtu":1500,"operstate":"UP","linkmode":"DEFAULT","link_type":"ether","address":"02:00:00:00:00:05",
		 "linkinfo":{"info_kind":"macvlan","info_data":{"mode":"bridge","bcqueuelen":1000,"usedbcqueuelen":1000}}},
		{"ifindex":6,"ifname":"other","linkinfo":{"info_kind":"other","info_data":{"mode":123}}},
		{"ifindex":8,"ifname":"macvlan1","link":"enp14s0","linkinfo":{"info_kind":"macvtap","info_data":{"mode":"bridge"}}},
		{"ifindex":2,"ifname":"enp14s0","flags":["UP"],"link_type":"ether"},
		{"ifindex":7,"ifname":"host-private","link":"enp14s0","linkinfo":{"info_kind":"macvlan","info_data":{"mode":"private"}}}
	]`))
	if got := interfaces[1]; got.MacvlanParent != "enp14s0" || got.MacvlanMode != "bridge" || len(got.Addresses) != 2 || len(got.DefaultRoutes) != 1 || got.DefaultRoutes[0].Gateway != "192.0.2.1" {
		t.Fatalf("lost macvlan topology or moved host IP configuration: %+v", got)
	}
	if got := interfaces[2]; got.MacvlanParent != "enp14s0" || got.MacvlanMode != "private" {
		t.Fatalf("lost non-bridge mode: %+v", got)
	}
	for _, i := range []int{0, 3} {
		data, err := json.Marshal(interfaces[i])
		if err != nil || strings.Contains(string(data), `"macvlan_`) || len(interfaces[i].Addresses) != 0 {
			t.Fatalf("non-macvlan link inherited topology or addresses: %s, %v", data, err)
		}
	}
}

func TestMacvlanLinksRequireCompleteLocalEvidence(t *testing.T) {
	const parent = `{"ifindex":2,"ifname":"eth0"}`
	const child = `{"ifindex":3,"ifname":"host0","link":"eth0","linkinfo":{"info_kind":"macvlan","info_data":{"mode":"bridge"}}}`
	const valid = `[` + parent + `,` + child + `]`
	for name, data := range map[string]string{
		"missing parent":    `[` + child + `]`,
		"self parent":       strings.Replace(valid, `"link":"eth0"`, `"link":"host0"`, 1),
		"changed parent":    strings.Replace(valid, `"ifindex":2`, `"ifindex":4`, 1),
		"changed child":     strings.Replace(valid, `"ifindex":3`, `"ifindex":4`, 1),
		"duplicate child":   `[` + parent + `,` + child + `,` + child + `]`,
		"duplicate parent":  `[` + parent + `,` + parent + `,` + child + `]`,
		"foreign index":     strings.Replace(valid, `"link":"eth0"`, `"link_index":2,"link_netnsid":0`, 1),
		"foreign namespace": strings.Replace(valid, `"link":`, `"link_netnsid":-1,"link":`, 1),
		"unknown mode":      strings.Replace(valid, `"bridge"`, `"unknown"`, 1),
		"missing mode":      strings.Replace(valid, `"mode":"bridge"`, ``, 1),
		"bad mode":          strings.Replace(valid, `"bridge"`, `1`, 1),
		"truncated":         strings.TrimSuffix(valid, `]`),
		"trailing value":    valid + ` []`,
		"oversized":         valid + strings.Repeat(" ", maxIPOutputBytes+1-len(valid)),
	} {
		t.Run(name, func(t *testing.T) {
			interfaces := []NetworkInterface{{Index: 2, Name: "eth0"}, {Index: 3, Name: "host0", Up: true}}
			before := append([]NetworkInterface(nil), interfaces...)
			applyMacvlanLinks(interfaces, []byte(data))
			if !reflect.DeepEqual(interfaces, before) {
				t.Fatalf("unconfirmed link changed inventory: %+v", interfaces)
			}
		})
	}
}

func TestMacvlanMissingIPPreservesInventory(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	interfaces := []NetworkInterface{{Index: 4, Name: "macvlan0", Up: true, Addresses: []NetworkAddress{{Address: "192.0.2.99"}}}}
	errs := collectLinuxInterfaceDetails(context.Background(), interfaces)
	if len(errs) != 2 || !strings.Contains(errs[0], "ipv4 default routes") || !strings.Contains(errs[1], "ipv6 default routes") {
		t.Fatalf("expected only existing route errors when ip is missing, got %v", errs)
	}
	if got := interfaces[0]; got.MacvlanParent != "" || got.MacvlanMode != "" || !got.Up || len(got.Addresses) != 1 || got.Addresses[0].Address != "192.0.2.99" {
		t.Fatalf("missing ip corrupted inventory: %+v", got)
	}
}
