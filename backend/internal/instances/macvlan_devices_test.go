package instances

import (
	"testing"

	"101cloud/backend/internal/platform"
)

func TestManagedMacvlanDevices(t *testing.T) {
	b := platform.Row{"mode": "macvlan", "parent_interface": "enp14s0", "host_interface": "macvlan0", "incus_network_name": "lan", "mtu": 1500}
	nic := platform.Row{"type": "nic", "name": "eth0", "network": "lan", "hwaddr": "00:16:3e:11:22:33"}
	expanded := platform.Row{"type": "nic", "name": "eth0", "network": "lan", "parent": "enp14s0", "nictype": "macvlan", "mtu": "1500"}
	m := platform.Row{"devices": platform.Row{"eth0": nic}, "expanded_devices": platform.Row{"eth0": expanded}}
	request := platform.Row{"devices": platform.Row{"eth0": platform.Row{"type": "nic", "name": "eth0", "network": "lan"}}}
	if workerCreatedDevices(m, request, b) != nil {
		t.Fatal("managed NIC with matching expanded parent rejected")
	}
	for _, invalid := range []struct {
		nic        platform.Row
		key, value string
	}{
		{nic, "parent", "enp14s0"}, {nic, "nictype", "macvlan"}, {nic, "mtu", "1500"}, {nic, "network", "other"},
		{expanded, "network", "other"}, {expanded, "parent", "macvlan0"}, {expanded, "nictype", "bridged"},
		{expanded, "mtu", "1400"}, {expanded, "ipv4.address", "192.168.1.21"},
	} {
		value, exists := invalid.nic[invalid.key]
		invalid.nic[invalid.key] = invalid.value
		if workerCreatedDevices(m, request, b) == nil {
			t.Fatalf("unapproved device option accepted: %s=%s", invalid.key, invalid.value)
		}
		if exists {
			invalid.nic[invalid.key] = value
		} else {
			delete(invalid.nic, invalid.key)
		}
	}
}
