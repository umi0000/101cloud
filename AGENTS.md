# 101Cloud 开发指南

## 项目和目录

101Cloud 是工作室内部的自助算力面板。当前主要管理 Incus 系统容器，支持共享 NVIDIA GPU、独立局域网 IP、Web 终端和内部额度计费；不要把支付、NAT 或虚拟机当成当前主要交付目标。

| 目录 | 职责 |
| --- | --- |
| `backend/` | Go、Gin、GORM、MySQL。负责认证、实例编排、资源准入、任务、配额和计费。接口契约见 `backend/openapi.json`，数据库结构见 `backend/sql/`。 |
| `host-agent/` | 独立 Go 模块。负责通过 Incus API 操作节点，以及采集 GPU、网络和实例状态。面板经 HTTPS、证书指纹和节点 Token 访问 Agent，不直接操作 Incus。 |
| `frontend/apps/web-antd/` | Vue 3、Vben Admin 5、Ant Design Vue。用户端和管理员端共用 API 客户端；生产静态文件嵌入面板二进制。 |
| `config/` | 部署示例，不是运行中服务器的配置。`docs-0/` 是早期调研和操作笔记，不是现行接口规范。 |

先读对应目录的 README，再核对源码和测试。历史笔记与源码冲突时，以实际接口、构建脚本和迁移为准。

## 换机开发

- 安装 Go **1.25+**、Node.js **22.18+ 的 22.x 或 24.x**、pnpm **10.33.4**。需要数据库集成测试时，使用隔离的 MySQL 实例，不连接生产库。
- 保留 `backend/` 与 `host-agent/` 的同级布局：`backend/go.mod` 通过 `replace` 引用 `../host-agent`。
- 迁移 Git 提交和需要保留的未提交源码；不要复制 `node_modules`、旧二进制、嵌入用的 `dist` 或生产凭据。个人开发配置在新机器单独建立。

在仓库根目录执行：

```bash
(cd frontend && pnpm install --frozen-lockfile)
(cd backend && go mod download)
(cd host-agent && go mod download)
./backend/build.sh --frontend-only
```

最后一步生成 `backend/internal/webui/dist/`。这是被 Git 忽略的 Go embed 输入；干净检出后，编译面板或测试引用 `webui` 的包前先生成它。启动前端开发服务器：`cd frontend && pnpm --filter @101cloud/web dev`。开发页面默认走同源 `/api/v1`，Vite 代理默认指向 `http://127.0.0.1:8080`，可用 `VITE_DEV_PROXY_TARGET` 覆盖。

本地面板配置参考 `config/config.env` 和 `backend/README.md`。`install` 用于首次初始化空库，`migrate` 用于升级已有库，`serve` 不会自动跑迁移。首次启动生成的管理员凭据不要写进代码或文档。开发环境单独生成主密钥；**迁移开发机不等于迁移生产服务，也不要为此重置生产主密钥**。

## 修改时守住这些边界

- **生产默认不碰。** 未经当前任务明确授权，不 SSH、不部署、不重启服务、不改数据库或节点配置。只读授权不包括启动或停止容器、跑迁移或改配额。不要照抄历史主机地址当目标。
- **任务成功不等于请求已发出。** 区分交付状态、节点观测状态和任务结果。超时或响应丢失时先查已有操作记录和实际状态，不盲目重放创建、开关机、变配、换卡或删除。用已有任务日志、租约和并发保护，不另造一套。
- **回收不能只看一个 404。** 确认实例归属和旧操作已结束，再核实实际资源已回收，最后释放 IP、GPU 和配额。实例用软删除保留任务与账务历史。状态刷新只读节点；不借刷新开关机、重放任务或释放资源。
- **不要混淆 GPU 数字。** 用户配额、已占用分配数、节点可调度名额和物理卡数是不同指标。价格和策略跟随实例套餐绑定的版本，不在前端或代码里硬编码。遇到 GPU 创建预检 404，先核对面板和 Agent 的版本，不要绕过预检或直接归咎于驱动。
- **前后端一起改契约。** API 改动同步更新 OpenAPI、前端类型和调用方。沿用会话 Cookie、CSRF、幂等键及接口已有的版本校验。不要在错误、任务日志、截图或测试数据里暴露密码、节点 Token、主密钥或完整上游响应。
- 不覆盖他人的工作树修改，不顺手重构无关模块。面向用户的说明默认用中文直说。

## 验证与构建

按改动选择范围，先跑相关测试，不默认跑整个 monorepo：

```bash
# 后端实例模块，按改动替换包名和测试选择器
(cd backend && go test ./internal/instances -run 'TestRefresh' -count=1)
# Agent 的 NVIDIA 探针
(cd host-agent && go test ./internal/node -run '^TestNVIDIAReadiness' -count=1)
# 前端详情页、状态标签和类型
(cd frontend && pnpm test:unit apps/web-antd/src/views/member/instances/detail.test.ts \
  apps/web-antd/src/views/admin/instances/detail.test.ts apps/web-antd/src/locales/enums.test.ts)
(cd frontend && pnpm --filter @101cloud/web typecheck)
```

MySQL 集成测试通过 `CLOUD_TEST_MYSQL_ADMIN_DSN` 连接隔离库；测试账号需能创建和删除测试数据库。未设置时相关测试会跳过，不能报成集成通过。UI 改动还要在本地浏览器打开实际页面验证；不要用生产会话做测试。

```bash
# 示例目标：Linux amd64。换目标机器时调整 GOARCH。
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 ./backend/build.sh -o bin/101cloud-panel
(cd host-agent && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/hostagent ./cmd/hostagent)
```

产物分别在 `backend/bin/101cloud-panel`、`host-agent/bin/hostagent`。构建不等于部署。经明确授权升级时，若面板开始依赖新 Agent 接口，应先升级并验证 Agent，再升级面板；例如 NVIDIA 预检依赖 `GET /agent/v1/nvidia/readiness`。生产配置、备份和回滚按部署文档从实际环境核对。
