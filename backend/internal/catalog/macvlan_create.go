package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"101cloud/backend/internal/platform"
	"gorm.io/gorm"
)

const macvlanCreateTask = "network.macvlan_create"

func requireMacvlanCreated(db *gorm.DB, b platform.Row) error {
	if platform.Text(b["mode"]) != "macvlan" || platform.Text(b["incus_network_name"]) == "" {
		return nil
	}
	task, err := platform.Get(db, "tasks", platform.Uint(b["create_task_id"]), false)
	if err != nil {
		return err
	}
	if platform.Text(task["task_type"]) != macvlanCreateTask || platform.Uint(task["node_id"]) != platform.Uint(b["node_id"]) || !macvlanConfirmed(task) {
		return conflict("Incus 托管网络尚未创建成功，请先查看创建任务。")
	}
	return nil
}

func macvlanConfirmed(task platform.Row) bool {
	if platform.Text(task["status"]) == "cancelled" {
		result := networkMap(jsonValue(task["result_redacted"]))
		return platform.Bool(networkMap(result["force_stop"])["reconciliation_completed"])
	}
	return platform.Text(task["status"]) == "succeeded"
}

// Never adopt an unrelated same-name network, including after a lost POST response.
func macvlanMatches(b, n platform.Row) bool {
	cfg := networkMap(n["config"])
	return platform.Uint(b["create_task_id"]) != 0 && platform.Uint(b["id"]) != 0 &&
		n["managed"] == true && n["type"] == "macvlan" && n["name"] == platform.Text(b["incus_network_name"]) &&
		(n["project"] == nil || n["project"] == platform.Text(b["project_name"])) &&
		(n["status"] == nil || n["status"] == "Created") &&
		cfg["parent"] == platform.Text(b["parent_interface"]) && platform.Text(cfg["vlan"]) == "" &&
		platform.Text(cfg["mtu"]) == platform.Text(b["mtu"]) &&
		cfg["user.101cloud.binding_id"] == platform.Text(b["id"]) && cfg["user.101cloud.task_id"] == platform.Text(b["create_task_id"])
}

// CheckMacvlanNetwork verifies the preset immediately before relying on its parent.
func CheckMacvlanNetwork(ctx context.Context, a *platform.App, node uint64, b platform.Row) error {
	name := platform.Text(b["incus_network_name"])
	if platform.Text(b["mode"]) != "macvlan" || name == "" {
		return nil
	}
	path := "/1.0/networks/" + url.PathEscape(name) + "?project=" + url.QueryEscape(platform.Text(b["project_name"]))
	resp, err := a.Agent(ctx, node, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if !macvlanMatches(b, networkMap(resp["metadata"])) {
		return conflict("Incus macvlan 网络类型、归属或父网卡与绑定不一致。")
	}
	return nil
}

func macvlanTaskBinding(ctx context.Context, a *platform.App, j platform.Job, originalID uint64) (platform.Row, error) {
	var params struct {
		Binding string `json:"binding_id"`
	}
	if err := json.Unmarshal(j.Parameters, &params); err != nil {
		return nil, err
	}
	b, err := platform.Get(a.DB.WithContext(ctx), "node_network_bindings", platform.Uint(params.Binding), false)
	if err != nil {
		return nil, err
	}
	if platform.Uint(b["create_task_id"]) != originalID || platform.Uint(b["node_id"]) != j.NodeID || platform.Text(b["mode"]) != "macvlan" || !validPresetName(platform.Text(b["incus_network_name"])) {
		return nil, conflict("网络创建任务与绑定不匹配。")
	}
	return b, nil
}

func createMacvlan(ctx context.Context, a *platform.App, j platform.Job) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	b, err := macvlanTaskBinding(ctx, a, j, j.ID)
	if err != nil {
		return err
	}
	name, parent := platform.Text(b["incus_network_name"]), platform.Text(b["parent_interface"])
	project := platform.Text(b["project_name"])
	path := "/1.0/networks?project=" + url.QueryEscape(project)
	inventory, err := a.Agent(ctx, j.NodeID, http.MethodGet, path+"&recursion=1", nil)
	if err != nil {
		return err
	}
	found := false
	for _, raw := range networkArray(inventory["metadata"]) {
		n := networkMap(raw)
		if n["name"] == name {
			return conflict("Incus 已有同名网络，不会覆盖或接管，请使用其他名称。")
		}
		if n["name"] == parent && n["managed"] == false {
			found = true
		}
	}
	if !found {
		return networkError("未在 Incus 中找到指定的非托管父网卡。")
	}
	// Linux may have links that Incus deliberately omits from its inventory.
	resources, err := a.Agent(ctx, j.NodeID, http.MethodGet, "/agent/v1/resources", nil)
	if err != nil {
		return err
	}
	parentUp := false
	for _, raw := range networkArray(resources["network_interfaces"]) {
		i := networkMap(raw)
		if i["name"] == name {
			return conflict("网络名与宿主机接口重名，请使用独立的 Incus 网络名。")
		}
		if i["name"] == parent && i["up"] == true && i["loopback"] != true && platform.Text(i["macvlan_parent"]) == "" {
			parentUp = true
		}
	}
	if !parentUp || len(networkArray(resources["network_errors"])) > 0 {
		return networkError("节点未能确认可用的容器父网卡。")
	}
	cfg := platform.Row{"parent": parent, "user.101cloud.binding_id": platform.Text(b["id"]), "user.101cloud.task_id": platform.Text(j.ID)}
	if mtu := platform.Text(b["mtu"]); mtu != "" {
		cfg["mtu"] = mtu
	}
	const key = "network.macvlan.create"
	if err = a.Step(ctx, j, key, "", "running"); err != nil {
		return err
	}
	response, sendErr := a.Agent(platform.WithTaskDispatch(ctx, j, key), j.NodeID, http.MethodPost, path, platform.Row{"name": name, "type": "macvlan", "config": cfg})
	if sendErr != nil && response["type"] == "error" {
		if code := platform.Uint(response["error_code"]); code >= 400 && code < 500 && code != http.StatusRequestTimeout {
			return networkError("Incus 拒绝创建网络，请检查网络名、项目权限及父网卡。")
		}
	}
	if op := platform.Text(response["operation"]); sendErr == nil && op != "" {
		ref, err := url.Parse(op)
		if err != nil || ref.Query().Get("project") != "" && ref.Query().Get("project") != project {
			return platform.Unknown(conflict("网络创建操作的项目与请求不一致。"))
		}
		q := ref.Query()
		q.Set("project", project)
		ref.RawQuery = q.Encode()
		if _, err = a.WaitOperation(ctx, j.NodeID, ref.String()); err != nil {
			return platform.Unknown(err)
		}
	}
	// Both synchronous creation and lost responses require positive identity
	// evidence. A failed observation may never authorize another POST.
	if err = CheckMacvlanNetwork(ctx, a, j.NodeID, b); err != nil {
		return platform.Unknown(err)
	}
	return a.Step(ctx, j, key, "", "succeeded")
}

func reconcileMacvlan(ctx context.Context, a *platform.App, j platform.Job) error {
	ctx, j, err := catalogReadOnlyJob(ctx, a, j)
	if err != nil {
		return err
	}
	root, ok := ctx.Value(catalogSourceTaskKey{}).(uint64)
	if !ok {
		return conflict("缺少原网络创建任务。")
	}
	return observeMacvlan(ctx, a, j, root)
}

func observeMacvlan(ctx context.Context, a *platform.App, j platform.Job, root uint64) error {
	b, err := macvlanTaskBinding(ctx, a, j, root)
	if err != nil {
		return err
	}
	return CheckMacvlanNetwork(ctx, a, j.NodeID, b)
}
