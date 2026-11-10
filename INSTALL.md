# PveKube 安装教程

> 维立方 PVE 管理面板。这里只有「怎么装起来」，原理与二开见 [`PVE管理平台开发文档.md`](PVE管理平台开发文档.md)。

整个安装就是三步：**装到一个目录 → 填 PVE 地址和密码 → 打开浏览器**。
不需要数据库、不需要 Nginx、不需要在 PVE 上装任何东西，面板只是调用 PVE 自己的 API（8006）。

---

## 一、先确认三件事

| 检查项 | 说明 |
|--------|------|
| 一台 Linux | Debian 12 / Ubuntu 22.04 及以上验证通过，其他带 systemd 的发行版一般也行 |
| 能访问 PVE 的 8006 | 在准备装面板的机器上执行：`curl -k https://<PVE地址>:8006` 有返回就通了 |
| PVE 的登录密码 | 默认账号 `root@pam`；也可以后面换成 API Token（见第五节） |

面板自己很轻：一个十几 MB 的二进制 + 一堆静态页面，**不用装数据库和中间件**。

---

## 二、方式一：一键脚本（推荐）

```bash
git clone https://gitee.com/cncsrf/PveKube.git
cd PveKube
sudo bash deploy.sh
```

执行后会依次问你四项，回车即用默认值：

```
PVE 地址（形如 https://10.0.0.10:8006）     ← 填 PVE 的地址，不写 https:// 会自动补
PVE 账号 [root@pam]                        ← 直接回车
PVE 密码（输入不回显）                      ← PVE 的 root 密码
面板监听端口 [8080]                         ← 直接回车，被占用再换
面板管理员新密码（至少 6 位）                ← 以后登录面板用的密码，跟 PVE 密码无关
再输一次
```

脚本会自动做完这些事：

1. 就地编译（机器上没装 Go 会先自动安装：优先 `apt install golang-go`，版本不够再拉官方压缩包），
   或者直接用同目录的预编译二进制，装到 **`/opt/pvekube`**；
2. 生成 `/opt/pvekube/config.json`（权限 600，面板密码以 `sha256(salt:密码)` 存，不存明文）；
3. 注册并开机自启 systemd 服务 `pvekube`，随即启动；
4. 没装 `novnc` 的话脚本会自动装上并接进面板，网页控制台立刻可用。

最后会打印访问地址：

```
面板地址 : http://10.0.0.10:8080
登录账号 : admin
登录密码 : 你刚才设置的面板密码
```

**没有外网、或不想在机器上装 Go**：把别处编好的 `pvekube` 二进制传到 `deploy.sh` 同目录，脚本优先用它，
不会去编译，也不需要 Go 环境。适合内网离线机器（GitHub/Gitee 的 Release 里也有各架构的成品）。

---

## 三、方式二：Docker

容器里没有 systemd，所以不用 `deploy.sh`，一条 `docker run` 就行。

**不用准备 `config.json`**：镜像首次启动会按命令行里的环境变量自动生成一份并写进数据卷。
也就是说，下面这条命令里的 `<...>` 填完就能跑，没有其它前置步骤。

```bash
docker run -d --name pvekube --restart unless-stopped \
  --network host \
  -v /opt/pvekube/data:/app/data \
  -v /usr/share/novnc:/app/web/static/novnc:ro \
  -e TZ=Asia/Shanghai \
  -e PVE_URL=https://<PVE地址>:8006 \
  -e PVE_PASSWORD='<PVE密码>' \
  ad80a1/pvekube:latest
```

然后浏览器打开 `http://<服务器IP>:8080`，账号 `admin`、密码 `admin888`，**登录后请立刻到「系统设置 → 账号安全」改密码**。

（想装的时候就把密码定下来，再加一行 `-e PANEL_PASSWORD='<自定义密码>'` 即可。）

**只认这几个环境变量**（其余都用默认值）：

| 变量 | 必填 | 说明 |
|------|------|------|
| `PVE_URL` | 是 | 必须带协议，如 `https://192.168.1.10:8006` |
| `PVE_PASSWORD` | 是 | PVE 的 `root@pam` 密码；用 Token 时改填 `PVE_TOKEN_ID` + `PVE_TOKEN_SECRET` |
| `PANEL_PASSWORD` | 否 | 面板登录密码；不填默认 `admin888`，建议登录后到「系统设置 → 账号安全」改掉 |
| `PVE_USER` | 否 | 默认 `root@pam` |
| `PVE_NAME` | 否 | 首页显示的实例名，默认「PVE 主机」 |
| `PVE_INSECURE` | 否 | 默认 `true`（PVE 自签证书必须为 true） |
| `PANEL_USER` | 否 | 默认 `admin` |
| `LISTEN` | 否 | 默认 `:8080`，被占用改成 `:8090` |
| `DATA_DIR` | 否 | 默认取配置文件所在目录，容器里就是 `/app/data` |

**几个要注意的地方**：

- **用 `--network host`**：docker 默认 bridge 网络访问 PVE 的 8006 常报 `no route to host`，用宿主机网络最省事。
  host 模式下 `-p` 参数无效，端口只由 `LISTEN` 决定。
- **配置文件只生成一次**：`config.json` 落到数据卷后，之后启动一律以文件为准、不再读环境变量。
  想改地址/密码，直接编辑 `/opt/pvekube/data/config.json` 再 `docker restart pvekube`，
  或者删掉这个文件让环境变量重新生效。
- **网页控制台需要 noVNC**：上面命令里那行 `-v /usr/share/novnc:...` 就是给它用的，
  宿主机先执行 `apt install -y novnc`。不装、不挂只会让控制台提示「缺少 noVNC 组件」，其它功能正常。
- **数据持久化**：`-v /opt/pvekube/data:/app/data` 不能省，`config.json`、站点文案、审计日志都在里面。

也可以用仓库里的 `docker-compose.yml`（先把里面的 PVE 地址、密码改成自己的）：

```bash
docker compose up -d
```

> 镜像已发布在 Docker Hub：`docker pull ad80a1/pvekube:latest`。想自己构建就 `git clone` 后 `docker build -t pvekube:local .`，
> 再把命令里的镜像名换成 `pvekube:local`。

---

## 四、装完必须做的三件事

1. **登录改密码**：右上角头像 → 账号安全。改完会自动退出，用新密码重新登录。
2. **改站点名称**：系统配置 → 站点信息（默认「维立方 PVE 管理面板」）。改文案不需要重启。
3. **确认控制台可用**：随便进一台虚拟机 → 控制台。页面若提示「缺少 noVNC 组件」，说明静态文件没到位：
   ```bash
   apt install -y novnc
   cp -r /usr/share/novnc/. /opt/pvekube/web/static/novnc/
   ```
   （`deploy.sh` 再跑一次会自动安装并接入，不用手工拷；升级也不会把已接入的 noVNC 弄丢。）

---

## 五、改用 API Token（可选，更安全）

密码写进配置文件终究不如 Token 干净，PVE 支持给面板单独建一个凭证：

1. PVE 界面 → 数据中心 → 权限 → API 令牌 → 添加，用户选 `root@pam`，令牌 ID 填 `panel`；
2. 复制生成的一次性密钥；
3. 改 `config.json`：

```json
"pve": {
  "user": "root@pam",
  "tokenId": "panel",
  "tokenSecret": "粘贴密钥",
  "password": "",
  ...
}
```

4. `systemctl restart pvekube`（容器则 `docker restart pvekube`）。

> **Docker 部署想一步到位**：首次启动时直接把 `-e PVE_PASSWORD=...` 换成
> `-e PVE_TOKEN_ID=root@pam!panel -e PVE_TOKEN_SECRET=...`，且不要同时给 `PVE_PASSWORD`，
> 面板就会以 Token 模式生成配置（Token 优先，密码字段留空）。

> **唯一例外：网页控制台**。PVE 的 `vncwebsocket` 只认账号密码换来的票据，所以**用纯 Token
> 部署时控制台不可用**，其余功能都正常。要控制台就保留 `password`。

---

## 六、日常维护

| 操作 | 命令 |
|------|------|
| 看状态 | `systemctl status pvekube` |
| 看日志 | `journalctl -u pvekube -f`（容器：`docker logs -f pvekube`） |
| 改端口 / 改 PVE 地址 | 改 `/opt/pvekube/config.json` → `systemctl restart pvekube` |
| 升级 | 拉新代码后**重跑 `sudo bash deploy.sh`**：保留 config.json，只换程序和页面 |
| 备份 | 备份面板自带的 zip（系统配置 → 数据备份），或直接备份 `/opt/pvekube/data` 和 `config.json` |
| 卸载 | `systemctl disable --now pvekube && rm -rf /opt/pvekube /etc/systemd/system/pvekube.service` |

> 改 `config.json`（端口、PVE 地址、密码）必须重启服务才生效；站点名称、页脚这类文案改完即时生效。

---

## 七、常见问题

**打不开页面**

```bash
systemctl status pvekube          # 服务是否在跑
ss -lntp | grep 8080             # 端口是否在听
journalctl -u pvekube -n 50      # 有没有报错
```
端口被占用就改 `config.json` 的 `listen`（如 `:8090`）后重启。服务器有防火墙记得放行。

**登录后每个页面都提示「PVE 连接异常」**

面板连不上 PVE。按顺序排：`curl -k https://<PVE地址>:8006` 通不通 → `config.json` 里地址端口对不对 →
PVE 是自签证书时 `insecureTLS` 必须为 `true` → PVE 账号密码对不对。

**报 `PVE API 596`（某个节点上的列表空、字段显示 `—`）**

这是 PVE 集群里**两节点版本不一致、经由入口节点代理**导致的，面板已内置「节点级请求自动直连」处理。
如果仍出现，说明目标节点本身连不上，单独 `curl` 一下那个节点的 8006。

**控制台黑屏 / 404**

缺 noVNC 静态资源，见第四节第 3 条；另外反代场景要放行 WebSocket（`Upgrade` / `Connection` 头）。

**忘了面板密码**

重新生成一个哈希写回 `config.json`，然后重启（`salt` 随便改不改都行，改了两者要配套）：

```bash
SALT=$(sed -n 's/.*"salt": *"\([^"]*\)".*/\1/p' /opt/pvekube/config.json)
printf '%s' "$SALT:<新密码>" | sha256sum      # 输出的十六进制填到 passwordHash，salt 不用动
systemctl restart pvekube
```

**虚拟机 IP 显示 `—`**

面板拿不到客户机 IP。装了 QEMU Guest Agent（PVE 里勾上 Agent 选项 + 客户机内装 `qemu-guest-agent`）
就会自动显示；没装的机器显示 `—` 属正常。
