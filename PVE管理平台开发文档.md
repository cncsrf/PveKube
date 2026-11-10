# PveKube（维立方 PVE 管理面板）— 开发文档与实现说明

> 面向「接手这个项目、要改代码」的读者。只写对后续二次开发有意义的：架构、接口契约、
> 关键流程的真实实现、踩过的坑与背后原因。（逐次改动的内部流水账 `HANDOVER.md` 含内网信息，
> 不随仓库发布；本文是唯一权威的设计文档。）
> 产品介绍与部署步骤在 `README.md`。

## 版本更新日志

### v1.1（2026-11-10）
- 新增 **2.7 Docker 部署与环境变量**：`config.LoadOrInit()` 的首启生成流程、环境变量与
  `config.json` 字段的完整映射、`--network host` 的原因、镜像构建（内网 `apk add` 会失败）注意点。
- 5.1 补充配置文件两种来源与「明文只出现在 `pve.password`」的权限约定；8.3 补默认密码条目。

### v1.0（2026-11-10）
- 首版。覆盖：分层架构、PVE 客户端与节点隔离（596）、创建/快照/备份/迁移/控制台全流程、
  API 全表、二开指引、安全设计、排错手册。
- 同期落地的两项重要机制：**节点级接口自动直连**（根治跨版本节点 `PVE API 596`）、
  **安全加固**（登录限流、SameSite、XSS 转义、路径校验、WS Origin、API Token 认证）。

---

## 目录

1. [项目概述](#1-项目概述)
2. [部署与安装](#2-部署与安装)
3. [系统架构详解](#3-系统架构详解)
4. [核心流程实现](#4-核心流程实现)
5. [配置与本地数据](#5-配置与本地数据)
6. [API 参考](#6-api-参考)
7. [二次开发指南](#7-二次开发指南)
8. [安全设计](#8-安全设计)
9. [排错手册](#9-排错手册)
10. [已知限制与路线图](#10-已知限制与路线图)

---

# 1. 项目概述

## 1.1 定位与边界

PVE 官方面板功能完整但界面偏工程师向。本项目是它的**补充界面**，不替代、不接管：

| 做 | 不做 |
|---|---|
| 调 PVE 官方 REST API（8006）做展示与下发 | 不在 PVE 节点上装 agent、不装 daemon |
| 一个二进制 + 一个 config.json 即可交付 | 不依赖 Prometheus / SSH / 外部数据库 |
| 围绕「当前节点」组织界面，支持切节点与迁移 | 不做集群编排（创建/加入集群、quorum、HA） |
| 单个管理员账号，内网自用 | 不做多租户 / RBAC / 组织架构 |

**边界铁律**：所有虚拟化操作最终都由 PVE 的 `pvedaemon` / `qemu-server` 执行。面板只是
「拼参数 + 转发 + 展示」。任何「面板自己实现一套虚拟化逻辑」的想法都要先否掉。

## 1.2 技术栈与硬约束

| 项 | 选择 | 原因 |
|---|---|---|
| 语言 | Go（**仅标准库**） | 单文件分发、无运行时依赖、审计面小 |
| HTTP 路由 | `net/http` + Go 1.22 方法路由（`GET /api/vms/{vmid}`） | 免第三方路由库 |
| 前端 | 原生 HTML/CSS/ES6 | 无 npm、无构建、改完刷新即生效 |
| WebSocket | 自研 `internal/wsproxy`（RFC6455 子集） | 只为 VNC 逐帧透传，避免引 gorilla |
| 持久化 | JSONL（审计/采样）+ JSON（配置/会话/计划） | 零依赖，可直接 `cat`/`grep` |
| 图表 | 自研 canvas 折线（`home.js` / `monitor.js`） | 不引 ECharts（体积 + 离线部署） |

**硬约束（改代码前先确认没破坏）**：

1. 不引入任何第三方 Go 依赖（`go.mod` 里不应出现 require 的第三方模块）；
2. 不引入前端构建链（不许 npm/webpack/TS 编译进流程）；
3. 单文件控制在 500 行左右，超了就按职责拆；
4. 不改 PVE 节点的任何配置（唯一例外是用户在 PVE 侧自行开 API Token / 放行 8006）。

## 1.3 系统架构

```
┌──────────────────── 浏览器（原生 JS） ─────────────────────┐
│  页面：index / vms / create / vm-detail / iso / disks /     │
│        nodes / monitor / settings / console / login         │
│  公共：api.js（fetch 封装 + esc + 格式化）  app.js（顶栏/节点）│
└───────────────────────────┬────────────────────────────────┘
                            │ fetch('/api/...')  Cookie: panel_session
                            ▼
┌──────────────────── 面板进程（单二进制, :8080） ────────────┐
│  internal/api  路由 → 会话校验 → 参数校验 → 审计 → 响应      │
│  internal/pve  PVE REST 客户端（认证 / CSRF / 直连 / 解包）  │
│  internal/store 审计 JSONL                                  │
│  internal/wsproxy VNC WebSocket 透传                        │
│  静态托管 web/static（无构建）                               │
└───────────────┬─────────────────────────────┬──────────────┘
                │ /cluster/*（集群级）          │ /nodes/<node>/*（节点级）
                ▼                              ▼
        入口节点 8006                    目标节点 8006（自动直连）
        （config.pve.url）               （cluster/status 里的 IP）
```

三条链路必须记住：

1. **浏览器只认面板自己的会话 Cookie**，PVE 凭据永不出服务端。
2. **集群级接口走 `config.pve.url`，节点级接口自动直连目标节点**（见 3.4，这是本项目最容易踩的坑）。
3. **面板不缓存业务数据**，只有少数「慢且变化慢」的聚合结果做秒级复用（见 3.6）。

## 1.4 与 KVM 平台（VirtKube）的关系

两个项目**同作者、同 UI 视觉规范、后端完全独立**，可互相参照但不可混改：

| | KVM 平台（VirtKube） | 本项目 |
|---|---|---|
| 后端 | Python / Flask + SQLite + 多节点 Agent | Go 单二进制 + JSON 文件，无 Agent |
| 管理对象 | 自建 libvirt/KVM 集群 | Proxmox VE 集群 |
| 控制台 | websockify + noVNC | 自带 WS 代理 + noVNC |
| 数据来源 | 各节点 Agent 上报 + DB | 实时查 PVE API |

改 UI 可参考 KVM（其交互是「基准」，本项目向它对齐）；改后端千万别照搬 —— 那边有 DB 和 Agent，
这边没有。

---

# 2. 部署与安装

## 2.1 环境要求

- **Go 1.22+**（用到 `net/http` 的方法路由模式，低版本编不过）
- 一台能访问 PVE `8006` 的 Linux（Debian/Ubuntu 常见；面板本身与 PVE 可同机也可异机）
- PVE 侧一个 API 账号：`root@pam`，或专用用户 + 角色（写操作至少 `PVEAdmin`，只读 `PVEAuditor`）
- 网页控制台需要 noVNC 静态资源（不随仓库分发，见 2.4）

> **只想装起来用，不用看本章**：直接按 [`INSTALL.md`](INSTALL.md) 走 `deploy.sh` 或 Docker。
> 本章是给改代码的人看的编译 / 运行方式。

## 2.2 编译与首次运行

```bash
# 1) 生成管理员密码哈希（salt 自己定，示例用 pvekube）
go run ./tools/hashpwd pvekube '你的登录密码'

# 2) 复制配置模板，填入上一步的 hash 与 PVE 连接信息
cp config.example.json config.json

# 3) 编译 + 前台运行
go build -o pvekube ./cmd/server
./pvekube -config config.json
```

浏览器访问 `http://<面板IP>:8080`。

**编译验证的固定动作**（每次改完 `.go` 都要跑）：

```bash
go vet ./... && go build -o /tmp/pvekube ./cmd/server
```

> 线上实例（作者自用环境）仍在 `/opt/pve-panel`、服务名 `pve-panel`，是历史部署名；
> 新装一律 `/opt/pvekube` + `pvekube.service`（`deploy.sh` 自动生成）。两者代码完全一致，
> 只是路径不同，看日志时别搞混。

## 2.3 systemd

> `deploy.sh` 会按下面的内容**自动生成** unit（服务名 `pvekube`、目录 `/opt/pvekube`）；
> 手工部署照抄即可，改的只有路径。

```ini
[Unit]
Description=PveKube - Proxmox VE 管理面板
After=network-online.target
Wants=network-online.target

[Service]
WorkingDirectory=/opt/pvekube
ExecStart=/opt/pvekube/pvekube -config /opt/pvekube/config.json
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
```

```bash
systemctl daemon-reload && systemctl enable --now pvekube
journalctl -u pvekube -f
```

**部署目录约定**：可执行文件、`config.json`、`web/static/` 必须在同一个工作目录下
（静态目录是相对路径 `web/static` 找的）；`dataDir` 首次启动自动创建。

## 2.4 noVNC 资源

`deploy.sh` 检测到 `/usr/share/novnc` 会自动拷进 `web/static/novnc/`，手工方式如下：

```bash
apt install novnc
mkdir -p web/static/novnc && cp -r /usr/share/novnc/* web/static/novnc/
```

`console.html` 从 `web/static/novnc/` 加载。目录不存在时页面会空白 —— 这是控制台黑屏的
第一嫌疑，比「WS 连不上」更常见。

## 2.5 PVE 侧准备

| 场景 | 做法 | 注意事项 |
|---|---|---|
| 密码登录 | `pve.user=root@pam`，`pve.password` 填真实密码 | 面板自动换 ticket，2h 有效、提前 10 分钟续期 |
| API Token（推荐） | PVE → 数据中心 → 权限 → API 令牌，建 `root@pam!panel`，填 `tokenId=panel`、`tokenSecret=<密钥>` | 密钥 PVE 只显示一次；Token 优先于密码 |
| 只读 | 用 `PVEAuditor` 角色 | 面板不拦写操作，由 PVE 拒绝并回传错误 |
| 网页控制台 | **必须用账号密码** | PVE 的 `vncwebsocket` 只认 Cookie ticket，不认 Token |

Token 的完整凭据格式是 `user@realm!tokenid=secret`，代码里拼好后放 `Authorization: PVEAPIToken=...`。

## 2.6 反向代理与 HTTPS

面板自身**不提供 TLS**。跨网段/公网必须前置 Nginx/Caddy 终止 TLS 并反代到 `:8080`，
注意两点：

1. **不要**给面板传 `X-Forwarded-For` 并指望它据此限流 —— 面板只信 `RemoteAddr`
   （否则攻击者伪造头就能绕过登录限流）。真要按真实 IP 限流，得改代码并只信代理层写入的固定头。
2. Cookie 的 `Secure` 依据 `r.TLS != nil` 判断。反代终止 TLS 时面板看不到 TLS，不会加 `Secure`
   （仍有 `HttpOnly + SameSite=Lax`，内网可接受；对公网请评估）。

WebSocket 反代别忘了 `Upgrade`/`Connection` 头透传，否则控制台连不上：

```nginx
location /api/vms/ {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 3600s;
}
```

## 2.7 Docker 部署与环境变量

容器里没有 systemd，走的是 `docker run`；为了让第一次装的人不必手写 JSON，
`config.LoadOrInit()`（`internal/config/config.go`）实现了**「没有配置文件就按环境变量现生成一份」**。

### 2.7.1 启动流程

```
main.go: config.LoadOrInit(path)
   ├─ Load(path) 成功            → 直接用文件，env 全部忽略
   ├─ 文件不存在 && 有 PVE_URL   → fromEnv() 拼 Config → Save(path)（0600）→ 继续启动
   └─ 文件不存在 && 没有 PVE_URL → 报错退出，并提示三条安装路径
```

要点：

- **文件一旦存在就只认文件**。这条是刻意设计的：容器重启时若还去读 env，会把面板里改过的密码、
  改过的 PVE 地址打回旧值。要改配置就改文件后 `docker restart`，或删掉文件让 env 重新生效。
- `fromEnv` 生成的 salt 是 `crypto/rand` 的 16 位十六进制，`passwordHash` 与 `internal/api/auth.go`
  的 `hash(salt, password)` 完全同构（`sha256(salt + ":" + password)` 的 hex）。
- 生成后立刻落盘而不是只留内存，是为了让「面板备份 zip」「改密码写回」这些已有链路能正常工作
  （`saveConfigFile()` 需要目标文件存在）。

### 2.7.2 环境变量表

| 变量 | 对应字段 | 默认 | 说明 |
|---|---|---|---|
| `PVE_URL` | `pve.url` | — | **必填**，必须带 `http://` / `https://`，否则直接报错（最常见的手误） |
| `PVE_PASSWORD` | `pve.password` | — | 与 Token 二选一 |
| `PVE_TOKEN_ID` | `pve.tokenId` | — | 不含 `用户名@realm!` 前缀，如 `panel` |
| `PVE_TOKEN_SECRET` | `pve.tokenSecret` | — | 与 `PVE_TOKEN_ID` 同时给；**Token 优先，此时 password 被清空** |
| `PVE_USER` | `pve.user` | `root@pam` | |
| `PVE_NAME` | `pve.name` | `PVE 主机` | 首页显示的实例名 |
| `PVE_INSECURE` | `pve.insecureTLS` | `true` | `1/true/yes/on` 为真，`0/false/no/off` 为假 |
| `PANEL_USER` | `admin.username` | `admin` | |
| `PANEL_PASSWORD` | `admin.passwordHash` + `admin.salt` | `admin888` | 明文只在这里出现一次，落盘只有哈希 |
| `LISTEN` | `listen` | `:8080` | |
| `DATA_DIR` | `dataDir` | 配置文件所在目录 | 容器里天然是 `/app/data`，所以不必显式给 |

### 2.7.3 网络：为什么要 `--network host`

docker 默认 bridge 只做 NAT 到一个独立网段，访问另一个网段的 PVE `8006` 常直接
`no route to host`；用宿主机网络最省事，代价是 `-p` 失效、端口只由 `LISTEN` 决定。
如果坚持 bridge，必须保证容器能路由到 PVE，并显式 `-p 8080:8080`。

### 2.7.4 镜像构建注意事项

- `Dockerfile` 是多阶段构建（`golang:1.22-alpine` → `alpine:3.20`），运行镜像只有二进制 + `web/`
  静态页 + `ca-certificates` + `tzdata`，约 18MB。
- **在内网机器上 `docker build` 会失败**：`RUN apk add` 需要外网，没有外网时 `exit code 2`。
  正确姿势是在有外网的机器上构建后 `docker push`，内网只 `docker pull`。
- 自构建：`docker build -t pvekube:local .`，然后把命令里的镜像名换掉。
- `VOLUME /app/data` + `ENTRYPOINT` 固定 `-config /app/data/config.json`，所以数据卷必须挂到 `/app/data`。

---

# 3. 系统架构详解

## 3.1 代码结构与分层

```
PveKube/
├── cmd/server/main.go           加载配置 → 打开审计 → 建 PVE 客户端 → api.New → ListenAndServe
├── internal/
│   ├── config/config.go         Config / PVEInstance / AdminAccount + 缺省值兜底
│   ├── pve/                     【PVE API 层】只管「怎么和 PVE 说话」
│   │   ├── client.go            认证（ticket/Token）、CSRF、超时、节点直连路由、错误包装
│   │   ├── resources.go         节点/VM/存储/内容/RRD/版本/传感器/磁盘 读接口
│   │   ├── ops.go               创建/删除/快照/改配置/迁移/vzdump/VNC 票据 写接口
│   │   ├── agent.go             QEMU Guest Agent（IP / OS）
│   │   └── upload.go            ISO 流式上传（手工 multipart，禁 chunked）
│   ├── api/                     【业务层】路由、鉴权、校验、审计、缓存
│   │   ├── server.go            Server 结构、路由表、会话、统一响应、fail()
│   │   ├── auth.go              登录/登出/me/siteinfo/health、失败限流、Cookie
│   │   ├── resources.go         总览/节点/VM 列表/详情/ISO/审计 + 节点解析与缓存
│   │   ├── ops.go               电源操作、RRD
│   │   ├── vmops.go             创建/删除/快照/改配置/批量/备份/迁移/任务状态/附加信息
│   │   ├── storageops.go        ISO 上传删除、备份列表、物理磁盘
│   │   ├── console.go           VNC 票据 + WebSocket 对拷 + 节点地址解析
│   │   ├── monitor.go           健康监测聚合、时序、后台采样
│   │   ├── env.go               运行环境聚合（版本/软件源/网络/DNS/存储/磁盘）
│   │   ├── settings.go          站点信息/改密码/备份下载/恢复/清空审计
│   │   └── autobackup.go        自动备份计划、打包、清理、下载、删除
│   ├── wsproxy/                 RFC6455 极简实现（服务端 / 客户端两种视角）
│   └── store/audit.go           审计 JSONL（Add / List / Truncate / Reopen / 自动裁剪）
├── tools/hashpwd/               密码哈希小工具
├── deploy.sh                    一键安装/升级（装到 /opt/pvekube + 生成 config + systemd）
├── Dockerfile                   golang:1.22-alpine 编译 → alpine 运行，入口 -config /app/data/config.json
├── docker-compose.yml           容器编排（挂 ./data 与 /usr/share/novnc）
└── web/static/                  前端（无构建）
```

**分层规则**（违反一次后面就烂）：

- `pve` 包**不认业务**：只负责「发请求、解 data、包错误」，不判断「这台能不能删」。
- `api` 包**不拼 PVE 路径**：所有 `/api2/json/...` 只出现在 `pve` 包。
  例外是 `env.go` 用 `GetRaw(path)` 聚合零散只读接口，路径以常量形式写在业务侧（可接受，但不要扩散）。
- `api` 包不直接 `http.Client` 调 PVE；控制台是唯一例外（WS 需要 hijack，见 4.7）。

## 3.2 一次请求的完整链路

以 `GET /api/vms/110` 为例：

```
1. logMiddleware       打印 req GET /api/vms/110 from <ip> ua="..."
2. routes() 匹配      GET /api/vms/{vmid} → s.auth(handleVMDetail)
3. s.auth             读 Cookie panel_session → 查内存 sessions → 过期/不存在返回 401
4. handleVMDetail     PathValue("vmid") → s.findVM(110)（遍历 /cluster/resources 定位所在节点）
5. pve.GetVMConfig    GET /api2/json/nodes/<node>/qemu/110/config
                      └ baseFor() 识别 nodes/<node> → 改发该节点 IP（3.4）
                      └ login() 确保 ticket 有效（或走 Token）
                      └ decodeJSON() 剥掉 {"data":...}
6. writeOK            {"code":0,"data":{...}}
```

失败路径统一走 `s.fail(w, r, "动作", "目标", err)`：写日志 `[err] 动作 目标: 详情`、
写一条**失败审计**、把连接类错误翻译成「无法连接 PVE 主机」、返回 `502`。

## 3.3 PVE 客户端（`internal/pve/client.go`）

```go
type Client struct {
    cfg     config.PVEInstance
    http    *http.Client   // 20s 超时，普通 API
    httpBig *http.Client   // 2h 超时，只给 ISO 上传
    mu      sync.Mutex
    ticket  string         // 密码登录换来的会话 Cookie
    csrf    string         // 写操作必须的 CSRFPreventionToken
    expiry  time.Time      // ticket 过期时间（110 分钟）
    token   string         // 非空则走 Token 认证，不再换 ticket
    nodeBase func(string) string // 节点名 → 该节点 API 根地址（上层注入）
}
```

| 机制 | 实现 | 注意 |
|---|---|---|
| 认证优先级 | Token > 账号密码 | `token != ""` 时 `login()` 直接返回 nil |
| 写操作 | 统一带 `CSRFPreventionToken` | PVE 对 POST/PUT/DELETE 全部要求 |
| 错误 | `APIError{Status, Body}`，`Error()` = `PVE API <code>: <body>` | 前端只展示 msg，别泄露 body 里的内网信息 |
| 401 | `doBase` 清 ticket → 重登 → **重试一次** | 只重试一次，避免死循环 |
| 解包 | `decodeJSON` 直接解 `data` | 业务层不要再套一层 `.data` |
| 超时 | 普通 20s；上传走 `httpBig` 2h | 大 ISO 上传若用 20s 客户端必超时 |

**`GetRaw(path)`** 是聚合类接口的快捷方式：读任意只读 PVE 接口并返回解包后的 `any`，
`env.go` 靠它一次性取版本/订阅/时间/DNS/软件源等，不用为每个小接口写方法。

## 3.4 节点隔离模型与 596（本项目最核心的机制）

### 3.4.1 界面模型

面板同一时间只展示/操作**一个节点**（「当前节点」）：

```
Cookie panel_node 命中集群内节点 → 用它
否则                            → primaryNode()：钉在 config.pve.url 里的那台（按 cluster/status 的 IP 比对）
```

> **默认节点必须钉 IP，不能按名字排序取第一个**。节点改名（如 `pve` 改成带 IP 的名字）或扩缩容后
> 顺序会漂，表现为「打开面板默认到了另一台」。`primaryNode()` 就是这么修的。

节点 IP 由 `nodeIP(name)` 从 `/api2/json/cluster/status` 取（`type=node` 的 `ip` 字段），缓存 5 分钟；
`apiBase(name)` 拼成 `https://<ip>:8006`。

### 3.4.2 596 的成因

PVE 集群里，把请求打到**入口节点**、让它代理 `/nodes/<另一台>/...`，当两台节点 PVE 版本不一致
（现场是 9.0 对 9.1）时，代理层直接返回 `PVE API 596`，报文常为空。

症状（都源于同一件事，容易误判成多个 bug）：

- ISO / 存储池 / 物理磁盘列表空；
- 首页「PVE 版本」「根分区」显示 `—`，趋势图空白；
- 快照列表、任务状态查询失败；
- 运行环境页大面积为 `—`。

前端大量 `.catch(() => null)` 会把它**静默吞掉**，所以表面看只是「没数据」。

### 3.4.3 对策：`baseFor` 自动直连

```go
// client.go
func (c *Client) baseFor(path string) string {
    if c.nodeBase == nil { return c.cfg.URL }
    node := nodeOfPath(path)          // /api2/json/nodes/<node>/... → <node>
    if node == "" { return c.cfg.URL } // /cluster/* 等仍走入口
    if base := c.nodeBase(node); base != "" { return base }
    return c.cfg.URL
}
```

`api.New()` 注入解析器：

```go
client.SetNodeBaseResolver(func(node string) string { return s.apiBase(node) })
```

**收益**：`GetNodeStorage / GetStorageContent / GetNodeStatus / GetVMConfig / GetSnapshots /
GetTaskStatus / VmStart / MigrateVM / BackupVM / GetPhysicalDisks ...` 这些**普通方法全部自动直连**，
业务层零改动、零心智负担。

**新增节点级 PVE 调用时**：路径照常写 `/api2/json/nodes/<node>/...` 即可，
**不要**再新增 `xxxAt(base, node)` 版本。历史上为兼容写的
`GetVersionAt / GetNodeStatusAt / GetRRDDataAt / GetVMRRDDataAt / VNCProxyAt / postAt`
仍然保留（显式指定 base），不需要清理，但不要在新代码里扩散。

**唯一必须手写 base 的地方是控制台**：VNC 端口只在运行该 VM 的节点上监听，
`VNCProxyAt` 与 `wsproxy.DialClient` 都要显式用 `nodeHost(vm.Node, port)`（见 4.7）。

## 3.5 会话与鉴权

- 登录成功 → 24 字节随机 token（hex）→ 内存 `sessions[token]=expire`（24h）+ 落盘
  `dataDir/sessions.json` → **服务重启不掉线**。
- Cookie：`panel_session`（HttpOnly + SameSite=Lax，`r.TLS != nil` 时加 Secure）、
  `panel_user`（仅展示用，**不可作为身份依据**）。
- 所有业务路由包 `s.auth(...)`；未登录统一 `401 {"code":401,"msg":"未登录或会话已过期"}`，
  前端 `api.js` 收到 401 自动跳登录页。
- 改密码：校验原密码 → 新 salt/hash → 原子写回 `config.json`（留 `.bak`）→ **销毁其它会话**，
  只留当前浏览器。
- 登录限流：同来源 5 分钟内失败 10 次 → 锁 5 分钟（`429`）。来源取 `RemoteAddr`，
  **不信任 `X-Forwarded-For`**；失败表超过 4096 条时清理过期项。
- 密码比较用 `crypto/subtle.ConstantTimeCompare`（用户名和 hash 都比），避免时序侧信道。

**并发要点**：`cfg.Admin` 与 `ui` 有读写锁（`authMu` / `uiMu`），读写必须走
`adminAccount() / setAdminAccount() / uiSnapshot()`；`saveConfigFile()` 先复制再序列化，
不要在持锁期间做 IO。

## 3.6 缓存矩阵

| 数据 | TTL | 位置 | 为什么单独缓存 |
|---|---|---|---|
| 存储池 / 物理磁盘 / 节点 PVE 版本 | 15s | `nodeResTTL`（`resources.go`） | `disks/list` 每次要跑 `smartctl`（~0.5s） |
| 运行环境聚合 `/api/env` | 30s | `envCacheTTL`（按节点分桶） | 一次要打 8~10 个 PVE 接口 |
| 健康监测总览 `/api/monitor` | 5s | `monCacheTTL`（按节点分桶） | 前端 30s 轮询，只吸收连点/切页 |
| 温度 / SMART（远程命令，慢） | 30s | `monSlowTTL`（按节点分桶） | 两者各 400~500ms，变化极慢 |
| Guest Agent 的 IP/OS | 10 分钟 | `extrasTTL` | Agent 未装时每次都要等超时 |
| 节点 IP（`cluster/status`） | 5 分钟 | `nodeIPs`（`console.go`） | 节点 IP 基本不变，但每个请求都要用 |

约定：

1. **按节点分桶**：切节点不能读到上一个节点的缓存（`monCacheKey` 就是这个用途）。
2. 缓存只吸收「连续切页 / 手快重复请求」，不追求强一致；写操作后不主动失效
   （15~30s 内看到旧值属正常）。
3. 缓存都在进程内存里，重启即空；多实例部署不共享。

## 3.7 审计（`internal/store/audit.go`）

- append-only JSONL，`O_APPEND` 打开，写一条 `lines++`。
- 超过 `MaxEntries = 1000` 条 → 「读全部 → 取最后 1000 行 → 临时文件 + rename → **重开句柄**」。
  rename 会换 inode，不重开就会继续写已删除的旧文件（表现为审计「写了但查不到」）。
- 操作人取**配置里的管理员用户名**（`s.userOf`），不读 `panel_user` Cookie（客户端可改，能伪造审计）。
- 恢复面板备份后必须 `audit.Reopen()`，否则同上。
- 查询：`/api/audit?page&size&keyword&result`，`keyword` 匹配 action/target/user/ip。
- 失败操作也留痕：`s.fail()` 里写 `Result: "失败"` + 错误详情。

## 3.8 后台任务

`api.New()` 里启动两个 goroutine，各一个 60s ticker：

| 任务 | 入口 | 作用 |
|---|---|---|
| 监测采样 | `StartMonitorSampler()` → `sampleMonitorOnce()` | 每节点每分钟写一行温度/CPU/内存到 `monitor_history.jsonl`（PVE 9 已无 `sensors`，温度只能靠自己采样） |
| 自动备份 | `StartAutoBackupScheduler()` | 按 `backup.json` 的计划到点打包 |

两者都用 `s.cfg` 快照，不持有请求上下文；采样失败只记日志不重试（下一个 tick 再说）。

---

# 4. 核心流程实现

## 4.1 创建虚拟机

### 4.1.1 请求体（`POST /api/vms`）

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `name` | string | ✔ | 需过 `sanitizeName`（`^[A-Za-z0-9][A-Za-z0-9_\-.]{0,63}$`） |
| `vmid` | int | | ≤0 时自动取「现有最大 +1」（从 100 起） |
| `cores` | int | ✔ | 1~64 |
| `memoryMB` | int | ✔ | 前端用 GB 输入，后端存 MB |
| `diskGB` | int | ✔ | 系统盘大小 |
| `storage` | string | | 不传则自动挑（见下） |
| `iso` | string | | volid，如 `local:iso/debian.iso`；空 = 空壳机 |
| `bridge` | string | | 默认 `vmbr0` |
| `ostype` | string | | `l26` / `win11` / `win2022` ... |
| `bios` | string | | `seabios` / `ovmf` |
| `machine` | string | | `q35`（ovmf 会强制 q35） |
| `tags` | string | | 逗号分隔，经 `sanitizeTags` |
| `onboot` | bool | | 宿主机重启后自启 |
| `agent` | bool? | | 指针类型：**不传 = 开启**（`req.Agent == nil` 视为 true） |

### 4.1.2 发给 PVE 的参数（`pve.CreateVM`，POST `/nodes/<n>/qemu`）

```
vmid, name, cores, memory, sockets=1
scsihw=virtio-scsi-single
scsi0=<storage>:<GB>,iothread=1,ssd=1     # 短格式，PVE 自动分配卷名
net0=virtio,bridge=<bridge>,firewall=1
ide2=<volid>,media=cdrom                  # 仅在选了 ISO 时
ostype=l26|win10|win11|...
bios=ovmf, machine=q35, efidisk0=<storage>:1,efitype=4m   # 仅 ovmf
agent=1                                   # 默认开
tags=..., onboot=1, vga=std
boot=order=ide2;scsi0                     # 选了 ISO：光盘优先、硬盘兜底
boot=order=scsi0                          # 没选 ISO：直接硬盘引导
```

几个必须理解的点：

- **短格式 `storage:GB`** 对 `dir / lvmthin / zfs / lvm / rbd` 全通用，由 PVE 自动分配卷名；
  自己拼 `storage:vm-<id>-disk-0` 反而会在不同存储类型上失败。
- **`iothread=1` 要求 `scsihw` 是 virtio-scsi-single 或 virtio-scsi**，所以两者总是成对出现。
- **OVMF 三件套**：`bios=ovmf` 必须配 `machine=q35` + `efidisk0`，缺一个都起不来。
  前端 `onBiosChange()` 只负责把机型下拉切到 q35，真正的约束在后端兜底。
- **默认存储挑选顺序**：块设备类（`lvmthin / zfspool / lvm / rbd`）优先，`dir` 兜底；
  只考虑 `enabled && active && content 含 images` 的存储。
- **引导顺序必须跟着 ISO 走**：`boot` 是「按顺序尝试」的 bootindex 列表。挂了 ISO 却写成
  `order=scsi0`，BIOS 会先去啃空系统盘，装系统的人就卡在黑屏/引导失败上（曾踩过）。
  所以带 ISO 时一律 `order=ide2;scsi0`，装完弹出光盘自然落到硬盘。

### 4.1.3 返回值与后续

返回 `{upid, vmid, node}`。UPID 是 PVE 的任务号，前端拿它轮询进度（4.2）；
创建成功后前端还会调 `POST /api/vms/{id}/start` 自动开机。

## 4.2 任务轮询（UPID）

PVE 所有异步操作（创建/备份/迁移/快照）都返回 UPID。格式：

```
UPID:<节点名>:<pid>:<pstart>:<启动秒>:<类型>:<id>:<user>@<realm>:
      ↑ 第 2 段才是节点
```

面板的传输方式与解析（`handleTaskStatus`）：

1. **base64url（无填充）** 编码整个 UPID 当路径段 —— 原始 UPID 含冒号，不能直接进 URL；
2. 后端解码后 `SplitN(upid, ":", 3)`，校验 `segs[0] == "UPID"`、`segs[1]` 匹配 `safeNameRe`；
3. 用**第 2 段**查 `GET /nodes/<node>/tasks/<upid>/status`。

> **历史 BUG（已修）**：早期按第 1 段取节点，拿到的是常量 `UPID`，任务查询必然 404/失败，
> 表现为「进度条永远等不到结束，只在超时后提示失败」。
> 判定成功看 `status == "stopped"` && `exitstatus` 含 `OK`。

## 4.3 电源操作与批量

- 单台：`POST /api/vms/{vmid}/{start|shutdown|stop|reboot}`，先 `findVM` 定位节点再下发。
  **`stop` 是断电（PVE `status/stop`），`shutdown` 是软关机（`status/shutdown`，走客户机 ACPI）**——
  界面上「更多」里两个都给了：能正常关机就用软关机，卡死再用断电。审计里分别记成「断电关机 / 软关机」。
- 批量：`POST /api/batch`，`{ids:[...], action:"start|stop|reboot"}`，**1~50 台**；
  逐台判断状态（已运行就不重复 start），返回 `{"<vmid>": "已下发 UPID..."|"已在运行"|"失败: ..."}` 的 map。
  批量只给开/关/重启三种，**没有 shutdown**（一次几十台走 ACPI 会长时间挂着等你确认，不如断电干脆）。
- 面板**不做等待**：下发即返回，状态由列表页刷新体现。

## 4.4 快照

- 创建：`POST /api/vms/{id}/snapshots` `{name, desc, includeRam}`。
  `name` 为空自动生成 `snap-YYYYmmddHHMMSS`。
- 回滚：`POST /api/vms/{id}/snapshots/{snap}/rollback` —— **高危**，会丢弃快照之后的磁盘状态，
  前端必须二次确认。
- 删除：`DELETE /api/vms/{id}/snapshots/{snap}`。
- 快照名会拼进 URL，必须过 `sanitizeName`（PVE 允许的名字比 URL 安全字符宽）。
- `includeRam=true` 只有运行中的 VM 有意义，且会生成与内存等大的状态文件。

## 4.5 迁移

```
1. 前端选目标节点 → GET /api/vms/{id}/migrate-check?target=<node>   （MigrateCheck → /migrate 预检）
2. 预检返回是否可迁、需要多少本地磁盘、是否有 local 资源
3. POST /api/vms/{id}/migrate {target, online}
```

- **online 判定**：`req.Online || vm.Status == "running"` —— 运行中的机器强制在线迁移，
  否则 PVE 会拒绝（离线迁移要求先关机）。
- 源节点从 `findVM` 得出，**不是**当前节点；迁移后 VM 的 `node` 变化，列表/详情自动跟随
  （因为都走 `findVM`）。
- 跨节点迁移的请求要发到**源节点**（`/nodes/<源>/qemu/<id>/migrate`），`baseFor` 已自动处理。

## 4.6 备份（vzdump）

`POST /api/vms/{id}/backup {storage, mode, compress, notes}`：

| 参数 | 取值 | 说明 |
|---|---|---|
| `storage` | 存储名 | 必须是 `content` 含 `backup` 的存储；后端校验 `sanitizeName` |
| `mode` | `snapshot`（默认）/ `suspend` / `stop` | 运行中的机器用 snapshot 可在线备份 |
| `compress` | `zstd`（默认）/ `gzip` / `0` | |
| `notes` | string | 写入备份注释 |

备份列表 `GET /api/backups?vmid=&store=`：指定 `vmid` 就按该 VM 所在节点查，否则用当前节点；
不传 `store` 则遍历所有支持 backup 的存储。

## 4.7 控制台（noVNC）

```
① 浏览器  POST /api/vms/{id}/vncproxy
   后端 → 直连 VM 所在节点 POST /nodes/<n>/qemu/<id>/vncproxy?websocket=1
        → 得 {port, ticket, upid}
        → vncSessions[vmid] = {Node, Port, Ticket, Expires: now+30s}（顺手清过期项）
        ← {port, ticket}

② 浏览器  WS /api/vms/{id}/vnc-ws?port=&ticket=
   校验顺序：面板会话 → Origin 同源 → ticket/port/过期
   → Hijack 浏览器连接 → 回 101 → wsproxy.NewConn(服务端视角)
   → wsproxy.DialClient(节点:8006, /nodes/<n>/qemu/<id>/vncwebsocket?port&vncticket, PVE Cookie)
   → 两个 goroutine 双向 pipeFrames
```

必知要点：

1. **票据必须在 VM 所在节点签**（`VNCProxyAt` + `nodeHost`）。在别的节点签出来的 ticket
   拿去握手会被立刻断开 —— 表现就是「连上就黑屏/断开」。
2. **票据只有 ~30 秒有效期**（PVE 侧限制），所以流程必须是「先拿票、马上连」。
3. **Token 模式控制台不可用**：`vncwebsocket` 只认 Cookie 会话，`AuthCookie()` 会直接报错，
   提示改用密码登录。
4. `wsproxy` 只做透传：二进制帧、ping→pong、close；**单帧与续帧拼接总长都限 32MB**；
   掩码用 `crypto/rand`（RFC 要求不可预测），控制帧用**循环**处理而非递归。
5. **Origin 校验**只对带 Origin 的请求生效（浏览器一定会带）；非浏览器客户端不带 Origin 时放过，
   避免误伤脚本。

## 4.8 健康监测

`GET /api/monitor`（按节点）：

| 数据块 | 来源 | 说明 |
|---|---|---|
| 节点 CPU/内存/交换/根分区/负载 | `/nodes/<n>/status` | |
| CPU 型号 | 同上 `cpuinfo.model` | 前端 `cpuName()` 去噪（去 `Intel(R)`/`@ x.xGHz` 等） |
| 温度 | `/nodes/<n>/sensors` | **PVE 9 已移除该接口** → 自动隐藏并说明，历史温度靠本地采样 |
| 磁盘 SMART | `/nodes/<n>/disks/list` | 需要 root 才能跑 `smartctl` |
| VM TOP5 | `/cluster/resources` 过滤本节点 | 按 CPU 排序 |

`GET /api/monitor/history?range=1h|24h|7d`：

- CPU/内存/网络/PSI 来自节点 `rrddata`；
- **磁盘吞吐要累加每台 VM 的 RRD**（`nodeDiskIO`）—— 节点级 RRD 没有 `diskread/diskwrite`，
  只有 VM 级有；
- 温度来自本地采样文件，`nearestTemp()` 做时间对齐（采样点都晚于目标时间时返回**第一个**采样点，
  早期版本返回最后一个，导致最早那段时间温度跳到最新值）。

采样文件：`dataDir/monitor_history.jsonl`，每节点每分钟一行，`trimMonitorHistory()` 保留最近
5000 行（约 3.5 天）。

## 4.9 运行环境聚合（`/api/env`）

一次返回「PVE 主机概要页」能看到的全部只读信息：版本、订阅、时间/时区、DNS、软件源、网络、
存储池、物理磁盘、面板自身配置。设计原则是**逐项容错**：`envGet()` 单项失败返回 nil，
前端显示 `—`，绝不因为一个辅助接口失败导致整页 500。

缓存 30 秒（按节点分桶）—— 它一次要打 8~10 个 PVE 接口，实测 3.6s → 0.9s（缓存命中 3~15ms）。

## 4.10 面板自身的备份与恢复

- **手动下载**：`GET /api/settings/backup` → zip 内含 `config.json` + `ui.json` + `audit.jsonl`。
- **自动备份**：每分钟检查计划，到点写入 `dataDir/auto-backups/backup-YYYYmmdd-HHMMSS.zip`，
  按 `retention` 删最旧。
- **恢复**：`POST /api/settings/restore`（multipart，上限 32MB）：

  1. `MaxBytesReader` 限流 → 解 zip；
  2. **只认三个固定文件名**，且取 `filepath.Base`，忽略 zip 里的任何路径（防路径穿越）；
  3. `config.json` 必须能 `json.Valid`，否则中止；
  4. 覆盖前把旧文件挪到 `dataDir/restore-bak-<时间>/`；
  5. 恢复后 `audit.Reopen()`，`ui` 重新载入。

> **`config.json` 的改动要重启服务才生效**（PVE 客户端是按启动时的配置构造的）；
> `ui.json` 与审计是即时生效的。

## 4.11 光驱与启动顺序（详情页「挂载光盘 / 启动顺序」弹层）

装系统是虚拟机最高频的操作，而 PVE 原生把「换/弹 ISO」和「启动顺序」都塞在硬件弹层里，
二次封装时值得单独给一个入口。实现只有两个字段，走 `PUT /api/vms/{vmid}/config`：

| 字段 | 取值 | 效果 |
|---|---|---|
| `boot` | `ide2;scsi0` / `scsi0;ide2` | 转成 `boot=order=...`；设备名白名单 `^(ide\|sata\|scsi\|virtio\|nvme)\d+$\|^net\d+$`，最多 4 个 |
| `cdrom` | `""` 或 `"none"` | 弹出：`<光驱设备>=none,media=cdrom`（设备保留，随时可再挂） |
| `cdrom` | `local:iso/xxx.iso` | 挂载：`<光驱设备>=<volid>,media=cdrom` |

三个容易写错的地方：

1. **光驱设备名不能写死 `ide2`**。老虚拟机的光驱可能挂在 `sata0` / `scsi1`，
   所以要先用 `GetVMConfig` 反查哪个设备带 `media=cdrom`（`cdromDevKey()`），查不到才回退 `ide2`。
2. **弹出用 `none,media=cdrom`，不要 `delete` 设备**。删掉设备后想再挂得重新加槽位；
   留成空光驱，前端只需要改一个值。
3. **`boot` 改动要重启才生效**（PVE 在开机时把 order 翻译成 QEMU bootindex），
   所以前端保存后按运行状态提示「需重启生效」，别让人以为没改成功。

前端对应 `vm-detail.html`：入口放在右侧「常用操作」侧栏的「挂载光盘 / 启动顺序」，与 KVM 面板一致，
详情区不再额外占一张卡（`openCdromModal()` / `openBootModal()` / `closeCdrom()` / `closeBoot()` /
`saveCdrom()` / `saveBoot()`）：

- **挂载光盘**：打开弹层时才按 **VM 所在节点**拉 ISO（`GET /api/iso?node=<节点>`，当前节点未必是它的节点）；
  已挂载但不在本节点列表里的镜像单列一条「当前挂载」；第一项固定是「不挂载（弹出光盘）」。
- **启动顺序**：把 `boot=order=ide2;scsi0` 拆成设备列表，序号即 BIOS 实际尝试顺序，可上移 / 下移 /
  移除 / 追加（最多 4 个）；只剩一个时禁用移除（PVE 的 order 不能为空）；`efidisk` 是固件分区，
  不列为可引导设备。当前 order 里的设备即使已不在配置中（盘被删）也原样保留，不替用户改写。
- 两边保存后都调 `reloadCFG()` 重拉配置，让上面「配置信息」卡的光驱 / 引导顺序同步刷新。

---

# 5. 配置与本地数据

## 5.1 `config.json`

| 字段 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `listen` | string | `:8080` | 监听地址；不支持 TLS |
| `dataDir` | string | `./data` | 本地数据目录 |
| `admin.username` | string | `admin` | 面板登录名 |
| `admin.passwordHash` | string | — | `sha256(salt + ":" + password)` 十六进制，用 `tools/hashpwd` 生成 |
| `admin.salt` | string | — | 加盐值，改密码时自动换新 |
| `pve.name` | string | `PVE 主机` | 实例显示名 |
| `pve.url` | string | — | 入口节点 API，如 `https://<PVE-IP>:8006`；**默认节点也由它决定** |
| `pve.user` | string | `root@pam` | |
| `pve.password` | string | — | 与 Token 二选一（Token 优先） |
| `pve.tokenId` | string | — | 不含 `用户名@realm!` 前缀，如 `panel` |
| `pve.tokenSecret` | string | — | PVE 只显示一次 |
| `pve.insecureTLS` | bool | — | PVE 默认自签证书，内网一般为 `true` |

> **两种来源**：① 手工写（本节字段，`deploy.sh` 也是这么干的）；② 容器首启按环境变量生成（见 2.7）。
> 无论哪种，落盘后都只有 `admin.passwordHash` + `admin.salt`，**文件里不存明文面板密码**；
> 而 `pve.password` 是明文（面板要用它去换 ticket），所以文件权限固定 `0600`，且不要进版本库。

## 5.2 `dataDir`

| 文件 | 内容 | 备注 |
|---|---|---|
| `audit.jsonl` | 审计日志 | 上限 1000 条，自动裁最旧 |
| `sessions.json` | token → 过期时间 | 重启恢复登录态；删除即全员登出 |
| `ui.json` | 站点名称 / 页脚 | 与带密码的 `config.json` 分离 |
| `backup.json` | 自动备份计划 | 不含凭据 |
| `auto-backups/*.zip` | 自动备份产物 | 按 retention 清理 |
| `monitor_history.jsonl` | 温度采样 | 5000 行上限（约 3.5 天） |
| `restore-bak-<时间>/` | 恢复前的旧文件 | 手工回退用 |

## 5.3 前端资源与版本号

- 没有 npm/webpack：改 `web/static/*` 之后**刷新即可生效**（后端只做静态托管）。
- **被多页引用的资源必须统一升 `?v=`**：`api.js` / `app.js` / `home.js` / `monitor.js` / `style.css`。
  不升的后果是浏览器拿旧文件 —— 典型症状：新增的 `esc` 报 `esc is not defined`、
  CSS 改了没反应。
- **改 `.html` 必须重启服务**（静态目录与页面在启动时枚举），改纯 js/css 不用重启。
- 改 `.go` 必须重启（`systemctl restart pve-panel`）。

---

# 6. API 参考

除 `/api/login`、`/api/siteinfo`、`/api/health` 外，全部要求面板会话（Cookie `panel_session`）。
成功统一 `{"code":0,"data":...}`；失败 `{"code":<http code>,"msg":"..."}`。

## 6.1 认证与信息

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/login` | 登录；失败 10 次/5 分钟 → 429 |
| POST | `/api/logout` | 销毁会话 + 清 Cookie |
| GET | `/api/me` | 实例、节点清单、当前节点与 IP、站点文案、账号名 |
| GET | `/api/siteinfo` | 公开站点文案（登录页） |
| GET | `/api/health` | 公开探活，只回状态不回错误详情 |

## 6.2 概览与节点

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/overview` | 当前节点 + 本节点 VM（VMID 降序）+ 运行/停止计数 |
| GET | `/api/nodes` | 节点列表（`node / status / ip / pveVersion`） |
| POST | `/api/node` | 切换当前节点（写 Cookie `panel_node`） |
| GET | `/api/nodes/{node}/status` | 详细状态（CPU 型号/负载/SWAP/根分区） |
| GET | `/api/nodes/{node}/version` | PVE 版本（`release` 优先） |
| GET | `/api/nodes/{node}/storage` | 存储池（含容量） |
| GET | `/api/nodes/{node}/disks` | 物理磁盘（型号/序列号/健康/磨损） |
| GET | `/api/nodes/{node}/rrddata?timeframe&cf` | 节点时序 |

## 6.3 虚拟机

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/vms` | 当前节点 VM（VMID 降序；`?all=1` 全集群） |
| GET | `/api/vms/extras` | Guest Agent 的 IP/OS（10 分钟缓存） |
| POST | `/api/vms` | 创建（见 4.1） |
| GET | `/api/vms/{vmid}` | 详情（含 config） |
| DELETE | `/api/vms/{vmid}?confirm={vmid}` | 删除，**必须显式回传 VMID** |
| PUT | `/api/vms/{vmid}/config` | 改配置 / Cloud-Init / 引导顺序 / 光驱（指针字段，未传=不改；光驱见 4.11） |
| POST | `/api/vms/{vmid}/{start\|shutdown\|stop\|reboot}` | 电源（shutdown=软关机，stop=断电） |
| POST | `/api/batch` | 批量电源（1~50 台） |
| GET/POST | `/api/vms/{vmid}/snapshots` | 列表 / 创建 |
| DELETE | `/api/vms/{vmid}/snapshots/{snap}` | 删除 |
| POST | `/api/vms/{vmid}/snapshots/{snap}/rollback` | 回滚（高危） |
| GET | `/api/vms/{vmid}/rrddata?timeframe&cf` | VM 时序 |
| GET | `/api/vms/{vmid}/migrate-check?target=` | 迁移预检 |
| POST | `/api/vms/{vmid}/migrate` | 迁移 `{target, online}` |
| POST | `/api/vms/{vmid}/backup` | vzdump 备份 |
| GET | `/api/tasks/{b64}/status` | 任务状态（UPID 的 base64url） |
| POST | `/api/vms/{vmid}/vncproxy` | 创建 VNC 票据（30s 有效） |
| GET | `/api/vms/{vmid}/vnc-ws?port&ticket` | noVNC WebSocket（会话 + Origin 校验） |

**改配置的字段**（`PUT /api/vms/{id}/config`）：`cores` `memoryMB` `onboot` `agent` `tags` `name`
`ciuser` `cipassword` `sshkeys` `ipconfig0` `nameserver` `searchdomain`。
全部用指针类型，**未传的字段不修改**；Cloud-Init 字段留空视为不改（PVE 清空要用 `delete=`，
面板暂不支持）。

## 6.4 存储与镜像

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/iso` | 当前节点所有支持 iso 存储的镜像合集（`?node=` 可指定节点） |
| POST | `/api/iso/upload` | multipart：`storage` + `filename`，仅 `.iso` / `.img` |
| DELETE | `/api/iso?volid=` | 删除（从 volid 前缀解析存储名） |
| GET | `/api/backups?vmid=&store=` | 备份文件列表 |

## 6.5 监测与系统

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/monitor` | 健康总览（5s 缓存） |
| GET | `/api/monitor/history?range=1h\|24h\|7d` | 时序 |
| GET | `/api/env` | 运行环境聚合（30s 缓存） |
| GET | `/api/audit?page&size&keyword&result` | 审计分页 |
| POST | `/api/audit/clear` | 清空 |
| GET/PUT | `/api/settings`、`/api/settings/site` | 站点信息 |
| POST | `/api/settings/password` | 改密码（其它会话失效） |
| GET | `/api/settings/backup` | 下载面板备份 zip |
| POST | `/api/settings/restore` | 恢复（zip，32MB） |
| GET/PUT | `/api/autobackup` | 自动备份配置 + 产物列表 |
| POST | `/api/autobackup/run` | 立即备份 |
| GET/DELETE | `/api/autobackup/file?name=` | 下载 / 删除备份 |

---

# 7. 二次开发指南

## 7.1 新增一个只读接口

```go
// ① internal/pve/resources.go：路径照常写 nodes/<node>/...，自动直连
func (c *Client) GetNodeTimezone(node string) (map[string]any, error) {
    b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/time/timezone", node), nil)
    if err != nil {
        return nil, err
    }
    var m map[string]any
    return m, decodeJSON(b, &m)
}

// ② internal/api/xxx.go：handler 只做业务
func (s *Server) handleNodeTimezone(w http.ResponseWriter, r *http.Request) {
    node := r.PathValue("node")
    if !validNode(node) {          // 拼进 URL 的必须校验
        writeErr(w, 400, "节点名不合法")
        return
    }
    v, err := s.pve.GetNodeTimezone(node)
    if err != nil {
        s.fail(w, r, "查询时区", node, err)
        return
    }
    writeOK(w, v)
}

// ③ internal/api/server.go 的 routes() 注册
m.HandleFunc("GET /api/nodes/{node}/timezone", s.auth(s.handleNodeTimezone))

// ④ 前端
const tz = await API.get(`/api/nodes/${NODE}/timezone`);
```

**捷径**：只想透传某个零散只读接口时，用 `s.pve.GetRaw("/api2/json/...")`，
参考 `env.go` 的 `envGet()`。

## 7.2 新增一个写操作（三件事，缺一不可）

1. **参数校验**：拼进 URL 的（节点名、存储名、快照名）过 `sanitizeName` / `validNode`；
   数值做范围校验（参考 `handleVMConfigUpdate` 的 cores 1~64、memory 16~1048576）。
2. **写审计**：`s.recordAudit(w, r, "动作", "目标", upid)`；
   失败路径交给 `s.fail()`，它会自动写一条 `Result:"失败"` 的记录。
3. **高危要显式确认**：参考删除虚拟机 —— 要求请求方回传 `?confirm={vmid}`，
   前端弹窗让用户手输 VMID。删存储、删快照、回滚、恢复备份都属于这一类。

另外：写操作几乎都会返回 UPID，前端要能轮询（用 `handleTaskStatus` 那套 b64 编码）。

## 7.3 新增一个页面

1. 复制结构最简单的 `nodes.html` 改内容，引用 `api.js?v=<版本>`、`app.js?v=<版本>`、`style.css?v=<版本>`。
2. 页面脚本开头 `const me = await requireLogin(); if (!me) return;`（`api.js` 提供）。
3. 顶栏与导航由 `app.js` 统一渲染（按 `location.pathname` + `?tab=` 自动高亮）；
   新导航项加到 `app.js` 顶部的 `nav` 数组即可，页面本身不用写导航。
   右上角「节点胶囊」（切换 `panel_node`）与「头像菜单」（悬停展开，退出登录走 `/api/logout`）
   也在这里生成。
4. 表格行渲染**一律过 `esc()`**（见 8.2）。
5. 加完记得重启服务（新增了 `.html`）。

## 7.4 改 UI 的正确姿势

1. 视觉基准是 `vm-detail.html` + `style.css`，缺项回退同作者的 KVM 面板（VirtKube）；
   不要自创新样式，新样式统一进 `style.css`，不要散落内联。
2. 改 `style.css` / `api.js` 后**升所有页面的 `?v=`**（一条命令批量改，见 7.5）。
3. 改 `.html`/`.go` 要重启；纯 js/css 只需刷新。
4. 验证：
   ```bash
   node --check web/static/app.js          # 公共 js 语法
   # 内联脚本：抽出 <script> 内容逐个 node --check（见 7.5 的巡检脚本）
   ```
5. **表格「操作」列的下拉不要在页面里各写一份**：`app.js` 的 `toggleDD(id)` / `placeDropdown(el)`
   已处理好三件事 —— ① `.dropdown-menu` 是 `position:fixed`，必须 JS 给 `top/left`，
   不给就停在单元格里的静态位置（靠页面底部的行看起来像「点了没反应、菜单被表格裁掉」）；
   ② 下方空间不足时向上翻，左右夹在视口内；③ 菜单比视口高时内部滚动（`max-height` + `overflow-y`）。
   新页面只要按 `data-dd` + `.dropdown/.action-link/.dropdown-menu` 结构写节点，调 `toggleDD('xxx')` 即可。

## 7.5 本地验证与部署脚本（仓库外，作者自用）

项目**上级目录**下有一组不随项目发布的脚本（开发机本地）：

| 脚本 | 用途 |
|---|---|
| `push_panel.py` | 整目录 SFTP + 远端 `go vet && go build` + `systemctl restart pve-panel` |
| `push_web2.py` | 只推 `web/static`（改前端时用，免重启） |
| `cdp_check.py` | 无头 Chrome 巡检：注入会话 Cookie → 逐页收集 JS 异常/非 2xx + 截图 |
| `cdp_shot.py` | 单页截图 |
| `rsh.py` | 单条远程命令（Windows 上 sshpass 不可靠，用 paramiko 走跳板） |

> **关键经验**：无头浏览器里直接 `fetch('/api/login')` 有时序问题（Cookie 未落盘就跳页，
> 会被踢回登录页）。**先在服务端 curl 拿到 Cookie，再用 `Network.setCookie` 注入**最稳。

## 7.6 批量升前端版本号

```python
import io, glob, re
V = "20261110g"          # 每次改公共资源就换一个新值
for p in glob.glob(r"web/static/*.html"):
    s = io.open(p, encoding="utf-8", newline="").read()
    o = s
    for f in ("api.js", "app.js", "home.js", "monitor.js", "style.css"):
        attr = "src" if f.endswith(".js") else "href"
        s = re.sub(r'%s="%s(\?v=[^"]*)?"' % (attr, re.escape(f)),
                   '%s="%s?v=%s"' % (attr, f, V), s)
    if s != o:
        io.open(p, "w", encoding="utf-8", newline="").write(s)
```

## 7.7 换存储 / 加多实例

- **换掉审计存储**：`store.AuditStore` 的公开方法是 `Add / List / Truncate / Reopen`，
  换 SQLite 只需重写这个包，`api` 层不用动（注释里已经写明了这个意图）。
- **多 PVE 实例**：当前是单实例（`pve.Client` 单例 + `cfg.PVE`）。要支持多实例需改：
  ① `Client` 按实例名分池；② 当前实例也存 Cookie（如 `panel_inst`）；
  ③ 所有 handler 里 `s.pve` 换成 `s.client()`；④ 前端顶栏加实例切换。
  工作量集中在 ①②③，UI 改动很小。

---

# 8. 安全设计

## 8.1 威胁模型

假设面板部署在**内网**，只有一个管理员账号；攻击者可能拿到网络可达性、可能持有一个低权限
PVE 账号，但不应能通过面板越权或拿到 PVE 凭据。**不适合**直接暴露公网（见 8.3）。

## 8.2 已实现的防护

| 风险 | 处置 |
|---|---|
| 未登录访问业务接口 | 全部路由包 `s.auth()`；WS 在 handler 内单独校验 |
| 暴力破解 | 同来源 5 分钟 10 次失败锁 5 分钟；常量时间比较 |
| 会话长期有效 | 24h 过期；改密码销毁其它会话；Cookie `HttpOnly` |
| CSRF | Cookie 加 `SameSite=Lax`，跨站 POST 不带凭据 |
| 跨站 WebSocket 劫持 | `vnc-ws` 校验 `Origin` 与 `Host` 同源 |
| 路径注入 | 节点名/存储名/快照名统一 `validNode` / `sanitizeName` 后拼 URL |
| 备份包路径穿越 | 恢复只认 3 个固定文件名，取 `filepath.Base` |
| 存储型 XSS | 前端统一 `esc()`：VM 名、快照描述、ISO 文件名、磁盘型号、节点名 |
| 审计被伪造 | 操作人取配置账号，不读客户端 Cookie |
| 信息泄露 | `/api/health` 不回 PVE 错误详情；`/api/siteinfo` 不含凭据 |
| 内存/栈耗尽 | WS 单帧与拼接总长 32MB 上限、控制帧循环处理、审计行数上限 1000 |

**XSS 的具体规则**（前端最容易破的地方）：

```js
// 错
td.innerHTML = `<td>${vm.name}</td>`;
// 对
td.innerHTML = `<td>${esc(vm.name)}</td>`;
// 列表按钮不要塞进 onclick 字符串，用 data-* + 事件委托（参考 iso.html 的删除按钮）
<button class="act act-danger" data-volid="${esc(i.volid)}">删除</button>
```

## 8.3 已知限制（部署前自行评估）

1. **明文 HTTP**：面板不提供 TLS，公网/跨网段必须前置反代。
2. **密码哈希是 SHA-256 加盐，不是 KDF**：离线爆破成本低。升级路径：
   保留「旧格式可登录 → 登录成功后自动换成 PBKDF2/bcrypt」的兼容逻辑。
3. **单账号，无 RBAC**：面板账号权限 = 配置的 PVE 账号权限。
4. **备份 zip 含明文 PVE 密码与管理员哈希**：下载后妥善保存。
5. **限流是进程内内存态**：重启清零，多实例不共享。
6. 面板**不替代** PVE 的权限校验，最终权限以 PVE 账号为准。
7. **控制台依赖 PVE 的 Cookie 会话**：纯 Token 部署时不可用（设计如此，PVE 侧限制）。
8. **Docker 首启默认密码是 `admin888`**：为了少让用户填参数，`PANEL_PASSWORD` 没给时用固定默认值，
   启动日志会提示一次。部署后第一件事就是到「系统设置 → 账号安全」改掉。
   （历史版本曾随机生成并打印到日志，因「用户还得翻日志」被砍掉，别再改回去。）

---

# 9. 排错手册

## 9.1 现象对照表

| 现象 | 原因 | 处理 |
|---|---|---|
| 某节点列表空 / 字段 `—` / 报 `PVE API 596` | 节点级接口被入口节点代理，两节点 PVE 版本不一致 | 确认走 `client.go` 的 `baseFor`；检查 `cluster/status` 里该节点 IP 是否正确 |
| 控制台黑屏 / 连上就断 | ① 票据不是在 VM 所在节点签的 ② Token 模式 ③ noVNC 资源没放 | 看日志「创建控制台」是否成功；确认 `web/static/novnc` 存在 |
| 进度条永远等不到结束 | UPID 解析错节点（历史 BUG，已修） | 确认 `handleTaskStatus` 取的是 `segs[1]` |
| 温度卡片/曲线不显示 | PVE 9 移除了 `sensors` 接口，或没装 `lm-sensors` | 正常降级；旧版本才有数据 |
| 磁盘健康全是「未知」 | `disks/list` 要 root 跑 `smartctl` | 用 `root@pam` 或给 Token 相应权限 |
| ISO 上传 501 / 卡住 | PVE upload 不支持 chunked | 已手工拼 multipart 并声明 `Content-Length`，**不要改回 `io.Pipe`** |
| 恢复备份后密码/连接没变 | 只重载了 `ui.json`，`config.json` 需重启 | `systemctl restart pve-panel` |
| 恢复后审计不写了 | 替换了 `audit.jsonl` 的 inode | 代码已 `Reopen()`；手工换文件需重启 |
| 首页默认节点不是入口节点 | 节点改名后按名字排序会漂 | `primaryNode()` 已钉 `cfg.PVE.URL` 的 IP，核对配置 |
| 登录一直 429 | 触发失败限流 | 等 5 分钟或重启（限流是内存态） |
| 样式没生效 / `esc is not defined` | 静态资源被浏览器缓存 | 升 `?v=` 并强刷 |
| 虚拟机 IP 一直是 `—` | 未装 QEMU Guest Agent | 在 guest 内装 `qemu-guest-agent`；面板只认 Agent 上报 |

## 9.2 日志与现场

```bash
journalctl -u pve-panel -f                 # 实时
journalctl -u pve-panel --since '-30min' | grep '\[err\]'
```

- 每个请求一行：`req GET /api/vms/110 from 10.0.0.5 ua="..."`；
- 错误一行：`[err] <动作> <目标>: <详情>`，同时写入一条失败审计。

## 9.3 直接验证 PVE 侧

怀疑面板还是 PVE 时，用 curl 打 PVE 本体（对比「代理」与「直连」是定位 596 的标准动作）：

```bash
T=$(curl -sk -d 'username=root@pam&password=***' \
     https://<节点IP>:8006/api2/json/access/ticket \
   | python3 -c 'import sys,json;print(json.load(sys.stdin)["data"]["ticket"])')

curl -sk -b "PVEAuthCookie=$T" 'https://<节点IP>:8006/api2/json/nodes/<节点名>/storage?content=iso'
```

## 9.4 重置管理员密码

面板没有「忘记密码」入口，直接改 `config.json`：

```bash
cd /opt/pve-panel
go run ./tools/hashpwd <新salt> '<新密码>'     # 输出 hash
# 编辑 config.json 的 admin.passwordHash 与 admin.salt
systemctl restart pve-panel
```

---

# 10. 已知限制与路线图

## 10.1 当前不支持

| 能力 | 说明 |
|---|---|
| 集群管理 | 建集群、加节点、quorum、HA 一律不做（用 PVE 原生） |
| 多用户 / RBAC | 单管理员账号 |
| 模板镜像建机 | 页面有 TAB（标「待开发」），后端未接 `qm importdisk` |
| 备份一键恢复 | 高危，需预检 + 二次确认，暂只做「备份 + 列表 + 下载」 |
| 面板自身 TLS | 用反代 |
| 暗色主题 | 未做 |
| 告警通知 | 未做（只有健康评估） |

## 10.2 可扩展点（按性价比排序）

1. **模板镜像建机**：`qm importdisk` 导入 qcow2 后挂为 `scsi0`，需要新增
   `pve.ImportDisk()` + 上传模板文件的流式接口。
2. **密码哈希升级**：PBKDF2 + 登录后自动升级（兼容旧 `sha256(salt:pw)`）。
3. **定时快照 / 定时任务**：可直接复用 `autobackup.go` 的调度骨架（`computeNextRun` + ticker）。
4. **告警通知**：健康评估已算出红黄绿，只差一个 webhook 出口。
5. **多 PVE 实例**：见 7.7。

---

## 附：改动自查清单

提交前按这个清单过一遍：

- [ ] `go vet ./... && go build` 通过
- [ ] 新增的 PVE 调用没有写 `xxxAt`（除非是控制台）
- [ ] 拼进 URL 的外部字符串过了 `sanitizeName` / `validNode`
- [ ] 写操作写了审计，高危操作要求显式确认
- [ ] 前端插入 HTML 的每个服务端字段都过了 `esc()`
- [ ] 改了公共 js/css 就升了所有页面的 `?v=`
- [ ] 改了 `.html` / `.go` 就重启了服务
- [ ] 无头浏览器巡检过主要页面（JS 异常 0、非 2xx 0）
- [ ] `HANDOVER.md` 记了一条（改了什么 + 验收数据）
