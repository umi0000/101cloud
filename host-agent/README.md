# 101cloud 宿主机 Agent

Go 节点服务。业务后端只连接 Agent，Agent 通过本机 Unix socket 控制 Incus。用户、规格、pt 账本和跨节点调度留在业务后端。

本目录是独立 Go 模块。以下命令均在 `host-agent/` 目录执行。

初始化、后端接入和各类 API 的完整示例见 [Agent 使用指南](docs/AGENT使用指南.md)。

## NVIDIA runtime 就绪检查

受节点 Token 保护的 `GET /agent/v1/nvidia/readiness` 返回 `{"status":"ready"}`，或 `driver_library_mismatch`、`timeout`、`unavailable`。这是有时限的宿主机只读探测，不是 GPU 容量或负载指标；不改变驱动、模块、运行容器或自动升级设置。启用这项前置检查时，先更新相关节点的 Agent，再更新面板后端。

## Incus 管理 API 故障排查

健康检查、资源接口与后台指标采集共享本地 Incus 只读观测门控：最多两个在途观测，不排队；Incus 调用失败后冷却 5 秒，已有请求结束后只放行一次恢复探测。资源接口真正的 Incus 读取失败返回 502，冷却或并发拒绝返回 503；不以旧观测冒充成功。日志记录固定阶段及分类，不记录原始错误、令牌或查询参数。此门控不重试或修改正在运行的实例操作。

`systemctl is-active incus` 只能说明进程存在；Agent 的历史指标接口返回 200 也不表示 Incus 可用。可在宿主机从独立监控每 30 秒执行一次以下只读探针，连续三次失败告警，不自动重启：

```bash
timeout 5s curl --fail --silent --show-error \
  --unix-socket /var/lib/incus/unix.socket http://localhost/1.0 >/dev/null
```

故障未恢复时记录 `ss -xlnp` 的监听队列及所有者、`ps -L` 的守护进程线程状态、`/proc/<PID>/limits` 和 FD 数量、Incus 与内核日志。监听队列满和 `EAGAIN` 只能定位到连接积压，不证明守护进程死锁。若容器业务必须持续，只在确认本机 `incus.service` 使用 `KillMode=process`、默认或显式 `SIGTERM` 且无实例关闭钩子后，评估单独重启 `incus.service`；不要同时重启 socket 或 startup 单元。

## 快速开始

```bash
go build -o bin/hostagent ./cmd/hostagent

# endpoint 必须是后端实际访问的地址，带显式端口。
# 目录必须不存在；初始化不连接 Incus、不安装驱动、不修改宿主机网络。
bin/hostagent init --state-dir ./agent-state --endpoint https://127.0.0.1:8443

bin/hostagent -config ./agent-state/agent.json -check
bin/hostagent -config ./agent-state/agent.json
```

初始化自动生成：

| 文件 | 用途 |
| --- | --- |
| `agent.json` | 节点服务配置 |
| `server.crt` / `server.key` | 自签 HTTPS 证书与私钥 |
| `token` | 本节点随机认证密钥 |
| `connection.json` | 供业务后端导入的连接配置，包含地址、Token 和证书指纹 |

**把 `connection.json` 通过可信渠道导入后端即可，不需要客户端证书或 CA。** 它是管理员凭据，不应发给普通用户、提交源码、放进 URL 或记录日志。目录权限为 0700，敏感文件为 0600。初始化只打印文件位置，不打印 Token；重复初始化不会覆盖已有目录。

生产示例（仅供节点管理员执行，本项目开发不会自动执行）：

```bash
hostagent init --state-dir /etc/101cloud-agent --endpoint https://192.168.1.99:8443 --listen 192.168.1.99:8443
hostagent -config /etc/101cloud-agent/agent.json -check
```

默认监听地址由 endpoint 推导。endpoint 是节点可达地址，不能填写 `0.0.0.0`、`::` 等监听通配地址；需要通配监听时用独立的 `--listen`。证书 SAN 根据 endpoint 的 IP 或 DNS 自动生成。默认有效期为一年，可用 `--validity 8760h` 指定；不会在运行中静默更换证书。Incus socket 默认 `/var/lib/incus/unix.socket`，可用 `--incus-socket` 指定。

## 后端导入

连接文件格式：

```json
{
  "version": 1,
  "endpoint": "https://192.168.1.99:8443",
  "token": "<自动生成的节点密钥>",
  "server_cert_sha256": "<自签叶证书DER的SHA256，64位小写十六进制>"
}
```

以上展示格式，示例占位值不是有效凭据。后端 Go 接入：

```go
connection, err := client.LoadConnection("connection.json")
if err != nil {
    return err
}
httpClient, err := client.NewHTTPClient(connection)
if err != nil {
    return err
}
defer httpClient.CloseIdleConnections()
request, err := http.NewRequestWithContext(ctx, http.MethodGet, connection.Endpoint+"/agent/v1/health", nil)
if err != nil {
    return err
}
response, err := httpClient.Do(request)
if err != nil {
    return err
}
defer response.Body.Close()
```

导入 `101cloud/hostagent/client`，请求由客户端自动添加 `Authorization: Bearer ...`。客户端只允许访问该配置的 HTTPS origin，不跟随重定向、不使用环境 HTTP 代理，也没有会中断事件/备份流的全局短超时；调用方通过 context 设置操作期限。

连接配置还可由后端自己的节点录入接口解析为 `client.ConnectionConfig`，交给 `NewHTTPClient` 校验，不要求后端一定使用文件存储。当前项目提供的是 Agent 与 Go 客户端，不包含业务管理网页。

## 安全通信

- TLS 1.3 加密；后端逐次核对叶证书 SHA256 指纹、有效期、DNS/IP 和服务端用途，不接受指纹变化，不自动信任首次连接。
- 自签证书没有公共 CA 信任链，客户端使用显式导入的证书指纹作为信任锚，不是关闭验证后接受任意证书。
- 每个节点使用独立的 256 bit 随机 Token，以 base64url 无 padding 编码。Agent 恒定时间比较认证摘要；所有原生 API、扩展 API和升级通道都必须认证。
- Token 只通过 Authorization 请求头发送，不接受查询参数或 Cookie 认证，认证后不转发 Token 给 Incus。
- 审计不记录请求体、Authorization 和 URL 查询参数；Incus WebSocket 查询中的 secret 同样不会写入日志。
- 完整 Incus 管理权等同于宿主机管理员权限。只向业务后端开放管理端口，仍建议使用管理网/VPN 和来源防火墙。

证书或 Token 泄露时，先停止 Agent，再使用新状态目录重新初始化、更新服务配置并重新导入后端连接信息。不要把重新初始化当作自动信任换证。配置在启动时读取，重启服务会关闭旧连接与 WebSocket，但不停止用户实例。证书到期前须安排显式换证和重新导入；不提供隐式自动换证或旧凭据兼容窗口。

旧的 mTLS CA、客户端证书白名单、`agent-pki` 命令及旧客户端构造接口已移除，旧配置不会自动降级或继续兼容。

## 管理接口

| 路径 | 能力 |
| --- | --- |
| `/`、`/1.0`、`/1.0/*` | 完整 Incus 原生 API，含实例、项目、网络、存储、镜像、备份、操作、事件、exec/控制台 WebSocket 和 SFTP Upgrade |
| `GET /agent/v1/health` | 实时检查 Incus 连通性，不允许匿名访问 |
| `GET /agent/v1/resources` | 完整硬件、GPU负载，以及各接口IP/网段/默认路由/DNS的 `network_interfaces`、`system_dns`、`network_errors` |
| `PUT /agent/v1/instances/{name}/gpu?project=default` | 使用 UUID 配置 GPU，PCI 解析留在本机 |
| `POST /agent/v1/instances/cloud-init/prepare` | 仅为新建、尚未首次启动的停止容器核实 cloud-init 并移除固定禁用标记；虚拟机不适用 |
| `POST /agent/v1/network/ip-probe` | 在指定网卡上探测单个直连 IPv4 的 ARP 冲突，不分配、不预留地址 |
| `GET /agent/v1/instances/metrics?project=default` | 连续采样的实例CPU/内存与隐私安全GPU归属聚合，含新鲜度和质量 |
| `GET /agent/v1/instances/metrics/samples` | 有界内存快照增量补采，按Agent启动ID/序号去重，显式报告重启和缺口 |
| `GET /agent/v1/image-sources` | 固定可信 SimpleStreams 源列表，不接受用户 URL |
| `GET /agent/v1/image-sources/{source}/images` | 从实际目录发现 OS、发行版、架构、容器/虚拟机及 cloud/default 变体 |
| `GET /agent/v1/image-sources/{source}/images/{fingerprint}` | 按完整指纹从同一权威目录解析具体镜像 |

GPU 指标由宿主机 `nvidia-smi` 采集。每卡综合负载为 GPU 利用率与显存占用率的等权平均，节点负载为所有卡分数的等权平均；采样失败用 null 和错误说明表示，不作为空闲。它不是历史时间平均，也不保证仍有足够显存。字段和计算示例见使用指南第 5.2 节。

网络资源按接口索引和名称关联，不把一张卡的网关或DNS混给其他网卡。默认路由保留IPv4/IPv6、表、metric和ECMP权重；DNS区分resolved per-link、全局配置与本机stub，无法确定时报告错误。Linux路由需iproute2，resolved通过本机D-Bus查询，缺失时保留系统级文件后备但不猜per-link归属。后端可据此选择网卡和网络模板，但不能复制宿主IP或从网段推断可分配地址池。详见使用指南第5.2节。

Linux 上，`network_interfaces` 还可返回已有 macvlan 接口的 `macvlan_parent` 和 `macvlan_mode`。例如 `macvlan0` 上的 `enp14s0` / `bridge` 表示容器应挂到父接口 `enp14s0`，宿主机可在有地址的 `macvlan0` 上验证网段和探测冲突。Agent 仅读取链路信息，不创建或修改接口。旧版 Agent、非 Linux 或无法确认链路时省略这两个字段，不能据此假定是 bridge 模式。

IP 探测请求为 `{"interface":"ens18","address":"192.168.0.112"}`。结果区分发现占用、未发现冲突和未知；`available: true` 仅表示本次未发现冲突，不保证离线设备、DHCP或其他后端没有保留该地址。后端必须维护地址池和并发预留。仅 Linux 支持真实 ARP 探测，需 `CAP_NET_RAW`；更新部署时也要更新 systemd 单元，允许 `AF_PACKET` 和网卡发现所需的 `AF_NETLINK`。不能只替换二进制而沿用旧的地址族限制。详见使用指南第 5.4 节。

原生 API 的版本与扩展以节点 Incus 为准。请求超时不等于操作失败，后端应保存 operation ID 并核对状态，不能盲目重复创建或释放资源。跨节点迁移仍需后端编排连接地址、认证和失败恢复。

远程镜像发现只使用固定 `images`（`https://images.linuxcontainers.org`）源，通过锁定的 Incus v6.0.5 客户端读取实际 SimpleStreams，包括该源中的 Ubuntu 等实际 OS。目录可按 `os`、`release`、`architecture`、`instance_type`、`cloud_init` 过滤；架构使用 Incus 原生名称（如 `x86_64`、`aarch64`）。每条记录保留实际完整指纹与变体，`size_bytes` 是十进制字符串，只有实际 `cloud` 变体标记 cloud-init，默认变体不冒充 cloud。Canonical Ubuntu Cloud 的旧 LXD 元数据不受 SDK 支持，不列为可选源，不重写格式或指纹。不支持的目录格式返回422、源故障502、超时504，不返回伪造发行版或后备镜像。目录最多缓存2分钟，刷新限30秒/64MiB/32次HTTP请求，不跟随重定向、不使用环境HTTP代理。详见使用指南第5.8节。

下载仍走 `POST /1.0/images?project=...` 原生异步API，使用固定源 URL、`protocol: simplestreams` 与所选完整指纹；后端保存 operation ID 并在完成后用同项目 `GET /1.0/images/{fingerprint}` 核对架构/类型。发现目录不代表节点已有镜像，批量节点各自下载/核验，不会创建或改变实例。Agent 不自动安装 GPU 环境，也不改变已有镜像属性。

### 容器负载与隐私

Agent默认每5秒只读采样，采集期限4秒；可通过可选 `metrics` 配置的 `interval_seconds`（1–60）和 `timeout_seconds`（1–30）调整。原配置省略此项仍可启动。仅保留最近120个不可变内存快照，不写临时JSON或本地历史库。慢客户端不会持有采样锁阻塞采集。

CPU用累计计数差分和独立观测时间窗，首次/重启/缺测不构造差分；跨容量变化的窗口保留使用核数但归一化百分比为null，不拿GPU耗时当CPU窗口。GPU在Linux amd64/arm64上无CGO动态读取NVML，内部关联宿主PID/cgroup与设备引用，公开只返回每实例/每卡的统计值及匿名数量，不返回PID、命令行、进程名或路径。配置与实际观察取并集，可看到换卡后留在旧卡上的占用。进程复用、短任务已退出但仍有未归属活动、MPS/MIG/权限或驱动不支持均保守降级，不把无样本当0。

指标快照顶层 `host_quality`（`complete`、`attribution_complete`、`context_attribution_complete`、`reasons`）保留实例行合并前的全节点扫描、上下文归属、设备引用和库存质量；原 `quality` 仍汇总全部实例，包括缺少PID的Stopped实例。因此无关Stopped实例可使 `quality.attribution_complete=false`，但不会单独使 `host_quality.attribution_complete=false`。权限/扫描限额、未归属上下文或近期活动、未知设备引用、MIG归属不全、库存缺失、取消或陈旧采样仍会阻止宿主归属完整；仅缺失可选利用率可使 `complete=false` 而不否定 `attribution_complete`。宿主归属完整不表示GPU空闲。

所有质量对象显式输出 `context_attribution_complete`。稳定PID/starttime及cgroup祖先可以确认嵌套Docker进程属于外层Incus实例，不要求PID namespace相同；物理卡仅按可信设备rdev映射UUID，不按容器内 `nvidia0` 名称推断。已识别共享 `nvidiactl`/`nvidia-uvm` 引用使用 `gpu_shared_control_references`：只降低持有者及其卡的完整引用归属，不污染其他实例，不计为匿名未知引用。持有者的已验证进程数、显存和可用SM保留，`context_attribution_complete=true` 可以与 `attribution_complete=false` 并存；物理FD也不能证明共享引用仅涉及该卡，shared-only仍不能成为idle_candidate。宿主完整归属仍保守为false；真正未知引用、扫描失败及身份变化不能获得context-only例外。

每卡的可选指标原因（`gpu_utilization_no_samples` / `gpu_utilization_unknown` / `gpu_metric_unavailable` / `gpu_utilization_stale` / `gpu_utilization_identity_unconfirmed`）只进入该卡及所属实例的汇总，不把其他卡或实例的SM警告作为公共基础质量。顶层 `quality` 仍汇总全部行；`host_quality` 仍保留采集时可见的全节点设备指标警告和结构性不确定性，但不反向灌入实例。真正的未知上下文/活动、引用扫描失败、库存及整次采样过期等仍全局fail-closed。实例在某卡上经验证没有context时，若查询明确为空，或同卡另有已知持有者且利用率API可用，使用现有 `gpu_utilization_no_samples`，SM保持null、进程/引用/显存保持真实0；不支持/设备错误仍是警告，活跃持有者缺样本仍unknown。A持有共享控制引用时依旧full=false，不能移除或换绑；B在同一卡上可独立具有full=true的空闲证据，不能只凭指标文案推断换绑失败原因。

后端只有在新鲜完整采集、目标身份/运行态与原生物理配置均确认，且原生实际GPU集合是请求集合的子集时，才可把显式context证据用于纯新增。旧Agent缺字段时仍须完整归属为true；仍存在实例的移除、换绑及空闲判定不放宽。普通删除后的回收另有严格的目标缺席核对：原生身份及删除完成已确认后，重新采集完整 `project=*` 列表；原有 `host_quality.attribution_complete=true` 路径保留。仅当宿主显式full=false/context=true、原因仅为 `gpu_shared_control_references` 及受认可的可选指标原因、三个匿名计数均显式数值0，且至少一个非目标实例行明确证明稳定共享引用持有者时，后端才可将其他实例的已知共享引用与目标删除分离。不能仅凭context=true、GPU总显存为0或裁剪后的目标项目列表释放。

本地无GPU硬件回归：在Linux的 `host-agent` 目录运行 `go test ./internal/monitor -run 'TestVerifiedGPUContextsSurviveSharedControlReferences|TestSharedControlFailuresStayGlobalUnknown' -v`。fixtureReader向实际 `Engine.Sample` 注入NVML样本，临时proc树模拟Incus/systemd/嵌套Docker，`/dev/null`、`/dev/zero`、`/dev/random` 仅提供可stat的rdev，不打开GPU。日志仅输出安全布尔值/计数JSON（持有者context=true、full=false，无关实例两者true、匿名引用0），不需Incus、NVML、root或运行中的任务；root会跳过权限拒绝分支。非Linux默认跳过这些进程归属测试，交叉编译不代表已在Linux或真实GPU验收。

删除场景回归入口：`go test ./internal/monitor -run 'TestSampleAfterTargetDeletionPreservesOtherProjectSharedGPUHolder|TestSampleAfterTargetDeletionRejectsUnknownOrResidualEvidence' -v`，以及 `go test ./internal/node -run TestMetricsAllProjectsPreservesSampledHolderAfterTargetDeletion -v`。监控夹具通过实际 `Engine.Sample`、稳定proc/cgroup和字符设备rdev，先观察同卡跨项目的两个活跃实例，再删除目标进程及采集输入；断言新快照目标缺席、另一个共享持有者full=false/context=true且进程/显存/SM保留、三个匿名计数显式数值0，旧快照仍含目标。负例覆盖未知/孤儿NVML上下文、目标近期活动、引用失败、未知rdev、PID/cgroup/init身份变化及目标仍出现。节点HTTP回归使用实际Sample的物理卡持有者，核对latest/history的 `project=*` 保留其他项目同名实例和采集时序，不伪造共享质量字段。本地macOS通过一次性Go overlay启用相同rdev算法及Linux式proc夹具，monitor/node整包race通过；原平台边界不变，常规Agent全包race及vet也通过。未运行真实Linux内核、NVML或CUDA硬件。

证据范围：当前FD扫描仅检查归属于本次实例库存的进程；未归属宿主进程的FD不会进行设备引用扫描。因此匿名计数0表示没有**已观察到**的匿名上下文/活动或未解析设备引用，不是全宿主孤儿FD不存在、物理卡空闲或内核资源全部释放的证明。删除后的窄路径只分离明确由其他稳定实例持有的共享引用；未知/孤儿NVML上下文、近期活动、已扫描未知引用和扫描/身份失败仍阻止回收，不能借此假定未扫描的FD已获认证。测试是本地合成输入，不是实际Linux内核、NVML或CUDA硬件验收。

本轮逐卡/逐实例回归入口（尚未在此条目声明运行结果）：`go test ./internal/monitor -run 'TestGPUUtilizationNoSamplesClassification|TestEmptyOwnerUtilizationRequiresWorkingSamplingCapability|TestPerOwnerMetricQualityDoesNotLeakAcrossCardsOrInstances|TestVerifiedGPUContextsSurviveSharedControlReferences|TestSharedControlFailuresStayGlobalUnknown|TestUnsupportedUtilizationRetainsMemoryEvidence' -v`。核心夹具为A嵌套任务29% SM/678MiB/1进程且持有共享控制引用，B挂同卡但进程/引用/显存0且SMnull，C挂另一张卡并分别模拟正常无样本、unsupported、陈旧样本、未确认身份；A活跃卡不能出现C的指标警告，B只保留no_samples，C自身警告仍在其卡和实例汇总。另覆盖A同时配置两卡时实例可汇总另一卡的警告但活跃卡不继承，以及C未知context/上下文库存不全/引用扫描失败仍使所有实例完整归属false。非Linux运行须在一次性临时Go overlay中启用Linux式proc夹具与宿主Stat_t.rdev实现，并移除测试的Linux跳过；这种合成输入不是Linux内核或真实NVML验收，不应改动正式源码的平台边界。

本轮本地验收已完成（未部署）：临时Go overlay下的同卡夹具复现旧逻辑A=29%却继承no_samples、B=0进程却同时unknown/no_samples；修复后A的唯一原因是共享控制引用、29%/678MiB/1进程保留，B为完整归属且仅正常no_samples，C的空采样不再传播到A。逐卡/逐实例监控race夹具、macOS常规Agent全包race与vet、Linux/amd64交叉构建通过；非Linux主机未执行真实NVML、真实GPU或Linux内核热插拔，不作硬件验收承诺。历史已存采样不改写，仅之后的新采样使用新分类。

2026-11-07 本地修复验收（未部署）：在macOS常规Agent race回归及vet通过，节点API实际调用夹具验证add_only保留设备名/属性、请求重排不卸卡、原生额外卡及ETag竞争拒绝。Linux进程归属用临时Go overlay启用相同Stat_t.rdev算法及Linux式proc/cgroup夹具，修复前A共享引用使无关B归属false，修复后A context=true/full=false、B context/full=true、A进程1/显存678MiB保留、匿名未知引用0；监控夹具race回归通过。仅为本地合成/proc及NVML输入，非Linux内核运行、真实NVML或嵌套Docker CUDA硬件验收；未连接服务器、不停止业务任务。Linux/amd64产物已交叉构建。

顶层 `collection_started_at` 为实例/设备输入采集开始前记录的时间，UTC、微秒精度，覆盖后续GPU采样；它不是CPU窗口起点，也不能用 `collected_at` 减耗时替代。当前快照和历史samples都保留该字段，项目过滤不改变这两个宿主字段。原生删除已确认完成后的资源回收须使用 `collection_started_at` 严格晚于完成时间的新鲜、`collection_complete=true`、完整实例列表快照，并按目标身份核对实例确实缺席；默认要求 `host_quality.attribution_complete` 显式为true，其他实例已知共享引用只适用上文的窄路径，不能仅凭context字段、汇总质量或不存在某行释放。

`in_use / idle_candidate / unknown / not_attached` 是观察状态，不会自动释放或换卡。后端策略需用户开启、连续有效窗口及操作前后核对；`idle_candidate`不是原子安全释放授权，CUDA上下文不会迁移。SM利用率是进程样本聚合的近似值，不是算力份额或计费依据。Stopped实例可能因缺少原进程身份而unknown，不强行填0。必须在宿主PID/cgroup/device视图中运行；非root仅有Incus权限不保证有完整进程观测权限。

2026-11-05 GPU SM身份时间边界修复（尚未部署）：连续一致的PID/start/实例UUID/initStart保留首次身份确认时间，避免NVML延迟但仍新鲜的样本被每帧前移的时间边界误拒。PID复用、实例epoch变更或上下文消失仍重置，缺样本不缓存/补0，不改变maxAge或释放安全规则。全包race/vet、Linux amd64构建及Linux monitor回归通过；独立回环Agent与无网络临时容器实际CUDA分配验收8个采样均显示1进程/172MiB/SM0，设备引用未完全归属仍为null并保留警告。原业务实例和正式Agent未变，测试容器已清理。

上述修复已部署 `.111`，正式Agent SHA256 `91efd7af5a2aa80b27cf04b8e71ef54d312efe2cf205386325910110ead05484`，配置检查通过，重新启动后连续采样可读（HTTP200、collection_complete=true）。后端程序/PID和Nginx配置校验未变，无数据库迁移或业务实例/GPU变更。旧Agent程序、完整配置及前端入口记录保存在 `/var/backups/101cloud/20261105-gpu-monitor-repair/`；缺样本、扫描不完整及Stopped实例的未知值仍保留，不据此放宽释放安全门禁。

2026-11-05 后续空采样分类修复（未部署）：NVML增量查询没有新记录（NOT_FOUND或成功空输出）与unsupported/设备错误分开。只有该卡无context且查询明确无样本时发布 `gpu_utilization_no_samples`；SM仍为null，真实进程数/引用数/显存0保持。明确Stopped且无进程根时发布 `instance_not_running`，归因仍false、数值仍null；Running缺根仍是故障。实际运行且已挂GPU的业务实例通过回环临时Agent连续5点验证仅有no_samples、0进程/0引用/0显存，不再错误附加gpu_metric_unavailable。未启停业务实例。Agent race/vet和Linux monitor回归通过。

上述空采样分类已随前后端同步部署 `.111` `/srv/101cloud/releases/20261105-gpu-empty-sampling`。正式Agent SHA256 `3643d64f0ebe53ac3446cee674baa61c0de00bcb915a87ed7877cd17ddc3b054`，Agent/后端active，目标Running已挂GPU实例新采样仅no_samples、进程/引用/显存0、SMnull。未启停实例或变更挂载；原配置和程序在 `/var/backups/101cloud/20261105-gpu-empty-sampling/`，无迁移。

历史存储新增5张MySQL表（实例/GPU明细、实例/GPU汇总、采集游标），支持可配置bucket_seconds、独立有效时长、加权和/观测峰值及缺测。新库用 [init.sql](../backend/sql/init.sql)，已有库用 [指标升级脚本](../backend/sql/migrations/20261029_instance_metrics.sql)。本次没有实现尚未开发的业务后端入库器、历史查询服务或前端图表；DDL不会自动收集、聚合或清理历史。详细参数、隐私边界、计费与指标区别见使用指南第5.5–5.7节。

### GPU UUID配置

```json
{
  "gpu_uuids": ["GPU-7f665bf9-5911-4f71-ac6a-a66e32362574"],
  "allow_live": false,
  "add_only": false
}
```

- 多 UUID 为多卡，空数组移除 Agent 管理的显卡配置；只管理 `agent-gpu-N`，不静默删除其他 GPU 或 profile 配置。
- 默认要求实例已停止。`allow_live: true` 显式允许在线改入口，**不迁移 CUDA context、不杀旧进程、不保证旧卡显存释放**。
- `add_only` 可选，默认false；true时仍需运行态显式 `allow_live:true`，在实例锁及ETag保护下核对最新原生配置是请求集合的子集，拒绝隐式移除、未知物理映射和配置冲突。保留已有GPU的设备名和所有属性，只追加真正新增的卡；请求顺序变化不重命名/卸载旧卡。它不绕过后端指标、配额、库存或授权检查，不是释放授权；不支持此字段的旧Agent会拒绝而非降级执行。
- CPU 工作空间以后要在线接卡，应在首次启动前准备 `nvidia.runtime=true` 和库环境；热插卡不重新执行 NVIDIA 启动 hook。后端现对新建 GPU-ready 容器（包括初始 `gpu.count=0`）按所选 node/project 镜像能力冻结预备决定，并在原生创建请求中写入 `nvidia.runtime=true` 与 `nvidia.driver.capabilities=compute,utility`，首次启动前核对配置，不符拒绝交付。Agent 挂卡接口不因此变更，也不负责修复既有实例或原生导入，不自动重启。
- 使用 ETag 防止覆盖配置；返回 `operation_id`、`operation_completed`、`configuration_state`、`actual`、`etag`，失败不假定已回滚。
- `resource_release` 始终是 `not_verified`，配置成功不等于设备挂载和进程状态一致。配额、共享人数、计费和实际占用核验仍由业务层组织。

runtime 预备不授予设备：0GPU 不增加分配、配额占用、GPU 用量/计费或预留，仍由原来的显式分配流程、权限与释放安全门禁管理具体 GPU UUID；不启用 `nvidia.visible.devices=all`、unix-char 通配挂载或宿主根目录 bind。[Incus 维护者与社区示例](https://discuss.linuxcontainers.org/t/enabling-gpu-passthrough-post-launch/20062)说明：只有 runtime 时可获得 NVIDIA 用户态库，但未加 GPU 设备时 `nvidia-smi` 显示 `No devices were found`，之后再添加指定 GPU 设备才可使用。

GPU-ready 是镜像兼容性断言，不为宿主/容器安装 NVIDIA 内核驱动或 CUDA toolkit。宿主需事先具备与 Incus 兼容的 NVIDIA 驱动与注入依赖（例如 libnvidia-container / nvidia-container-cli）；缺少依赖时，这类新容器即使 0GPU 也可能首次启动失败，不会静默移除 NVIDIA 配置降级为 CPU。当前本地 Darwin 无实际 Incus/NVIDIA GPU 硬件，MySQL 与协议回归不能替代真实驱动库注入、CUDA 计算及设备隔离验收；硬件验收须另获授权。本改动不部署、不修改 Agent GPU 操作逻辑。

### 新实例首次启动前的 cloud-init 准备

受信任后端仅在创建流程、身份与配置核实完成后、首次启动前调用：

```http
POST /agent/v1/instances/cloud-init/prepare
Content-Type: application/json

{"project":"tenant","name":"new-instance","expected_uuid":"INCUS-UUID","expected_instance_id":"42","expected_image_fingerprint":"完整的64位镜像指纹"}
```

成功返回 `{"checked":true,"disabled_marker_removed":true}`；标记已经不存在（包括并发删除返回类型化 404）时返回 `disabled_marker_removed:false`。五个字段均必填且为非空字符串；拒绝未知字段、重复字段、尾随 JSON 和查询参数，项目必须显式提供，不默认到 `default`。

Agent 在指定项目内读取实例，并严格要求名称、项目、`volatile.uuid`、本地 `user.101cloud.instance_id` 归属标记及完整 `volatile.base_image` 均匹配，且状态文字和状态码均为 Stopped。只支持 `container`；停止虚拟机文件访问不受支持，返回 422，后端必须显式跳过虚拟机，不能把此能力当作所有实例的必需启动前置条件。身份/状态冲突返回 409，未安装 cloud-init 返回 422，其余文件访问/权限/传输错误失败关闭。

通过 Incus 文件 API 读取固定 `/usr/bin/cloud-init`、`/etc/cloud/cloud.cfg` 两个安装凭据（均须为文件），以及固定 `/etc/cloud/cloud-init.disabled`。在移除禁用标记前，检查 `/etc`、`/etc/cloud`、`/etc/cloud/cloud.cfg.d` 均为 root:root 所有且非组/其他可写的真实目录，然后仅在固定 `/etc/cloud/cloud.cfg.d/99-101cloud-preserve-hostname.cfg` 缺失时写入固定 `preserve_hostname: true\n`（root:root、0644）。已有文件仅在类型/所有权/模式和内容全部精确匹配时幂等跳过；冲突返回409，不覆盖客机配置。该系统级配置保证 cloud-init local 阶段早于 user-data 合并时也保留 Incus 分配的 hostname；仅 user-data 设置不足以阻止该早期动作。写入前及删除标记前再次核实身份和停止状态，写后只读确认。只有 Incus SDK 的类型化 HTTP404才表示缺失；403、超时或无效响应均失败关闭。同项目同名称操作使用现有实例锁串行化。不执行 guest exec、SSH、包安装、SSH keygen，也不改密码/密钥或管理脚本。

此端点不是通用修复接口：调用者负责将它限定在新建任务首次启动前，不得对源镜像、既有实例、重启或登录配置更新调用。它不会修改镜像、启动实例或执行首次启动逻辑；Incus 原生 API 的外部并发写入不受 Agent 实例锁保护。

## 构建与部署

需要 Go 1.24 或更新版本，Incus SDK 锁定 v6.0.5。

```bash
go test -race ./...
go vet ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/hostagent-linux-amd64 ./cmd/hostagent
```

`deploy/agent.example.json` 展示生成配置的结构，相对证书/Token 路径相对于配置文件目录。生产推荐直接使用初始化生成的配置，避免手写密钥和证书路径。

`deploy/101cloud-agent.service` 使用 `/usr/local/bin/hostagent` 和 `/etc/101cloud-agent/agent.json`。默认 root 运行并启用系统限制；专用用户加 Incus socket 管理组也属于高权限，不能视为宿主机隔离边界。

本地测试与协议烟测不代替真实节点验收。未经明确授权，不 SSH，不在服务器安装或启动 Agent；真实 Incus 实例、备份恢复和 NVIDIA 计算需在获得授权后验收。

## Ubuntu 宿主机 AppArmor 兼容性与持久化

### 适用情况

Ubuntu 25.04/25.10/26.04 宿主机上，Incus 非特权容器可能出现真实 SSH/PTY 内 `apt update` 挂起，但无终端的 Agent exec 可以成功的情况。已实测 Ubuntu 26.04 宿主机、Incus 6.0.5、Ubuntu 24.04 容器：APT 的 Ubuntu Pro 前置钩子启动 `systemctl`，其终止 `systemd-tty-ask-password-agent` 的信号被 AppArmor 拒绝，导致更新在下载前等待。

不能只凭 apt 慢就套用此方案。应先检查进程链与宿主机内核日志，确认 `apparmor="DENIED"`、`operation="signal"`、`comm="systemctl"` 和相关容器标签；网络、软件源、锁等待等其他问题需分别排查。Agent 不会自动修改下述参数。

Ubuntu 24.04 **宿主机**通常默认不启用这一项额外限制，因此可作为候选基线，但不保证所有更新、加固配置或内核/Incus组合均无此问题。仅把容器系统换为 Ubuntu 24.04 不足以规避宿主机限制。我们尚未在 Ubuntu 24.04 宿主机上完成同等验收。

### 检查与持久化

以下命令在 **Ubuntu 宿主机**执行，不是在容器中执行；先记录原值：

```bash
sysctl kernel.apparmor_restrict_unprivileged_unconfined
sysctl kernel.apparmor_restrict_unprivileged_userns
```

确认接受下面的安全取舍后，创建独立配置并只加载此文件：

```bash
sudo tee /etc/sysctl.d/99-incus-apparmor-compat.conf >/dev/null <<'EOF'
# Compatibility for Incus with Ubuntu's extra AppArmor restrictions.
kernel.apparmor_restrict_unprivileged_unconfined = 0
EOF

sudo sysctl -p /etc/sysctl.d/99-incus-apparmor-compat.conf
sysctl kernel.apparmor_restrict_unprivileged_unconfined
```

预期输出 `kernel.apparmor_restrict_unprivileged_unconfined = 0`。系统启动时会加载该配置；如其他 sysctl 配置也设置了同一项，需要检查加载顺序，避免后加载的文件覆盖回 1。不要顺带将 `kernel.apparmor_restrict_unprivileged_userns` 设为 0；本次验证中它始终保持 1。

### 现有容器与验收

仅修改运行时参数、重新 SSH，不一定刷新既有容器的安全上下文。本次在参数为 0 时，**通过 Host Agent 仅重启受影响容器**后，真实 SSH 下普通 `apt update` 才恢复，2.88 秒退出 0；systemd 与 CUDA 复验通过。

重启使用 Agent 代理的原生接口 `PUT /1.0/instances/{name}/state?project=default`，请求体为 `{"action":"restart","timeout":30,"force":false,"stateful":false}`。应等待异步操作成功及 systemd 就绪，再用真实 SSH/PTY 验证；不能仅用非交互 exec 判定修复。重启会中断该容器的会话和任务，须先确认可停机，不要批量重启其他实例。仅重启 Agent 服务不会替代容器重启。

如果运行时参数已经是 0、受影响容器也已重启验证，写入持久配置本身不需要再次重启容器或宿主机。

### 安全影响与回退

设为 0 **不是关闭整个 AppArmor**，也不取消非特权容器、UID/GID映射、seccomp、capabilities或资源配额。但它会在整台宿主机范围取消一层针对低权限 unconfined 进程切换 AppArmor profile 的额外防绕过限制，不只影响某一个容器。仍保持 userns 开关为 1，不等于这层防绕过能力没有减弱。多人可执行任意代码的平台应明确评估该取舍，不能把它描述成无安全影响的配置。

长期应验证兼容的内核、AppArmor和Incus版本组合，不能未经测试承诺升级一定修复。原理和上游讨论见 [Ubuntu 安全团队说明](https://discourse.ubuntu.com/t/understanding-apparmor-user-namespace-restriction/58007)、[Ubuntu 缺陷报告](https://bugs.launchpad.net/bugs/2109394)。

若该文件确实由上述步骤新建、且没有加入其他自定义项，可以这样撤销；运行时值应恢复为你事先记录的原值，下面以原值 1 为例：

```bash
sudo rm /etc/sysctl.d/99-incus-apparmor-compat.conf
sudo sysctl -w kernel.apparmor_restrict_unprivileged_unconfined=1
```

回退可能重新触发兼容性问题，也不能把已有进程的上下文恢复视为即时完成；需安排受影响容器的重启与复验。不要删除其他系统或管理员提供的 sysctl 文件。本节只是人工操作指南，Agent 初始化和启动不会自动执行这些变更。

## 本地验证记录

早期协议验收通过全包竞态测试、`go vet`、构建与Linux amd64交叉构建，执行了初始化、重复初始化拒绝和配置预检；使用真实Agent与Go后端客户端，通过导出的连接文件访问health、原生实例API和WebSocket。错误Token返回401，错误指纹在发送HTTP请求前被拒绝，Token未转发到Unix socket上游。该阶段Incus上游为本地协议测试服务；后续真实节点部署和GPU负载验收见下文。

### 容器指标验收记录

此前的只读验收通过全包竞态/静态检查、无CGO Linux amd64/arm64构建，以及Linux上的monitor、GPU reader、node回归测试；当时没有启动GPU负载。以下为后续真实负载验收结果。

此前MySQL 8.4.11临时库验证了37表初始化、原32表增量升级、幂等键、历史快照外键、CPU窗口和缺测/汇总约束，验证库已删除。

2026-10-29在192.168.0.111升级了正式Agent，保留原证书与Token；复用运行中的MySQL 8.4.11并初始化37表空业务库101cloud。真实CUDA负载暴露并修复systemd的init.scope与system.slice兄弟层级归属问题：使用内核cgroup挂载根确定容器边界，不再把PID 1的叶子组当成整个容器。另将上下文归属与设备引用完整性分开，保留已确认的进程数/显存/SM统计，但通用控制设备引用仍阻止空闲释放。

隔离容器agent-gpu-metrics-accept-fe25c31b实测GPU进程数1、显存220MiB、近似SM利用率95–96%；停止负载后回到idle_candidate、进程数0、显存0，最后已停止测试容器，未启停原有实例。最终代码通过全包竞态测试、go vet、Linux amd64/arm64构建及真实Linux monitor回归；最终部署产物再次验证了繁忙到空闲转换及公开响应隐私。

临时采集任务把真实数据保留在101cloud_metrics_accept_fe25c31b：150条实例样本、150条GPU样本、各1条日报汇总、1条增量游标；包含3个Agent启动流及12条进程数未知的样本。重复写入相同批次不增加样本或改变指标，未知值保持NULL，汇总按有效时长加权，不用未知点补零。正式业务库不写入验收业务数据。本次没有实现或部署长期后端采集器，采样验收结束后不会持续写MySQL；该库用于回看验收结果。升级备份保存在节点/var/lib/101cloud-agent-backups/fe25c31b，临时测试程序已移除。
