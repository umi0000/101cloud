package catalog

import (
	"errors"
	"net/netip"
	"strings"

	"101cloud/backend/internal/platform"
)

func validHostInterface(parent, name string) bool {
	return name == "" || (name != parent && len(name) <= 15 && networkName(name))
}

func validPresetName(name string) bool {
	return len(name) <= 15 && networkName(name) && !strings.Contains(name, ".") && !strings.HasPrefix(name, "-")
}

// Only accept a child whose Linux link metadata ties it to this parent.
// A matching IP on a VPN, VLAN or unrelated macvlan is not reachability evidence.
func macvlanInterface(interfaces []any, b platform.Row, start, end netip.Addr) (string, error) {
	parent, host := platform.Text(b["parent_interface"]), platform.Text(b["host_interface"])
	var parentUp, parentOnLink bool
	var child string
	for _, raw := range interfaces {
		iface := networkMap(raw)
		name := platform.Text(iface["name"])
		if name == "" || !platform.Bool(iface["up"]) || platform.Bool(iface["loopback"]) || platform.Text(iface["error"]) != "" {
			continue
		}
		if name == parent {
			if platform.Text(iface["macvlan_parent"]) != "" {
				return "", errors.New("容器父网卡不能填写宿主机的 macvlan 子接口，请选择它的上联网卡。")
			}
			parentUp = true
		} else if (host != "" && host != name) || iface["macvlan_parent"] != parent || iface["macvlan_mode"] != "bridge" {
			continue
		}
		for _, value := range networkArray(iface["addresses"]) {
			addr := networkMap(value)
			ip, err := netip.ParseAddr(platform.Text(addr["address"]))
			bits := platform.Uint(addr["prefix_length"])
			if err != nil || bits == 0 || bits > uint64(ip.BitLen()) || !ip.IsGlobalUnicast() {
				continue
			}
			prefix := netip.PrefixFrom(ip, int(bits))
			if !prefix.Contains(start) || !prefix.Contains(end) {
				continue
			}
			if name == parent {
				parentOnLink = true
			} else if child != "" && child != name {
				return "", errors.New("多个 macvlan 子接口可达目标网段，请明确指定宿主机通信网卡。")
			} else {
				child = name
			}
			break
		}
	}
	if !parentUp {
		return "", errors.New("未找到启用的容器父网卡，请检查节点接口。")
	}
	if child != "" {
		return child, nil
	}
	if host != "" {
		return "", errors.New("无法确认宿主机通信网卡，请检查其父接口、macvlan bridge 模式、地址前缀和 Agent 版本。")
	}
	if parentOnLink {
		return parent, nil
	}
	return "", errors.New("父网卡和对应的 macvlan bridge 子接口均未确认目标网段直连，请检查地址前缀和 Agent 版本。")
}
