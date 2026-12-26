package node

import (
	"bytes"
	"encoding/json"
	"io"
)

type ipJSONLink struct {
	Index     int             `json:"ifindex"`
	Name      string          `json:"ifname"`
	Parent    string          `json:"link"`
	LinkIndex json.RawMessage `json:"link_index"`
	NetNSID   json.RawMessage `json:"link_netnsid"`
	Info      struct {
		Kind string `json:"info_kind"`
		Data struct {
			Mode string `json:"mode"`
		} `json:"info_data"`
	} `json:"linkinfo"`
}

// applyMacvlanLinks only attaches topology when both ends agree with the
// interface inventory. A rename or removal between snapshots must not turn a
// different device into the parent. Keep all changes pending until EOF.
func applyMacvlanLinks(interfaces []NetworkInterface, data []byte) {
	if len(data) > maxIPOutputBytes {
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return
	}
	byName := make(map[string]int, len(interfaces))
	for i := range interfaces {
		byName[interfaces[i].Name] = i
	}
	links := make([]ipJSONLink, len(interfaces))
	for decoder.More() {
		var link ipJSONLink
		if err := decoder.Decode(&link); err != nil {
			if _, ok := err.(*json.UnmarshalTypeError); ok {
				continue // An unrelated link kind may use different data types.
			}
			return
		}
		i, ok := byName[link.Name]
		if !ok {
			continue
		}
		if link.Index != interfaces[i].Index || links[i].Index != 0 {
			delete(byName, link.Name) // Conflicting identity or duplicate row.
			continue
		}
		links[i] = link
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
		return
	}
	if _, err := decoder.Token(); err != io.EOF {
		return
	}
	for _, i := range byName {
		link := &links[i]
		// iproute2 uses link for local parents. A peer's link_index in a
		// different network namespace may collide with a local ifindex.
		if link.Info.Kind != "macvlan" || link.LinkIndex != nil || link.NetNSID != nil {
			continue
		}
		parent, ok := byName[link.Parent]
		if !ok || parent == i || links[parent].Index == 0 {
			continue
		}
		switch link.Info.Data.Mode {
		case "bridge", "private", "vepa", "passthru", "source":
			interfaces[i].MacvlanParent = link.Parent
			interfaces[i].MacvlanMode = link.Info.Data.Mode
		}
	}
}
