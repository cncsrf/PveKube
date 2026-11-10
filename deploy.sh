#!/usr/bin/env bash
# PveKube（维立方 PVE 管理面板）一键安装 / 升级脚本
#
#   首次安装 :  sudo bash deploy.sh
#   升级     :  sudo bash deploy.sh          （配置文件保留，只换二进制和前端）
#   全自动   :  sudo bash deploy.sh --pve https://10.0.0.10:8006 --pve-pass xxx \
#                                   --admin-pass xxx --port 8080 --yes
#
# 做了什么：装二进制 + 前端到 /opt/pvekube，生成 config.json，注册 systemd 服务并开机自启。
set -euo pipefail

APP=pvekube
INSTALL_DIR=/opt/pvekube
PORT=8080
PVE_URL=""
PVE_USER="root@pam"
PVE_PASS=""
ADMIN_PASS=""
FORCE=0
ASSUME_YES=0

SRC_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

c_green='\033[32m'; c_red='\033[31m'; c_dim='\033[2m'; c_bold='\033[1m'; c_off='\033[0m'
say()  { printf '%b\n' "$*"; }
ok()   { say "${c_green}✔${c_off} $*"; }
die()  { say "${c_red}✘ $*${c_off}" >&2; exit 1; }
step() { say "\n${c_bold}==> $*${c_off}"; }

usage() {
  cat <<'EOF'
用法: sudo bash deploy.sh [选项]

  --dir <路径>        安装目录，默认 /opt/pvekube
  --port <端口>       面板端口，默认 8080
  --pve <地址>        PVE 地址，如 https://10.0.0.10:8006
  --pve-user <账号>   PVE 账号，默认 root@pam
  --pve-pass <密码>   PVE 密码（也可改用 API Token，装完再改 config.json）
  --admin-pass <密码> 面板管理员密码
  --force             覆盖已有 config.json（会丢现有密码与 PVE 配置）
  --yes               不询问，用默认值 / 参数直装

不带参数的选项会交互式询问；`--pve-pass` 等敏感值建议交互输入，避免留在 shell 历史里。
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --dir)        INSTALL_DIR=${2:?}; shift 2 ;;
    --port)       PORT=${2:?}; shift 2 ;;
    --pve)        PVE_URL=${2:?}; shift 2 ;;
    --pve-user)   PVE_USER=${2:?}; shift 2 ;;
    --pve-pass)   PVE_PASS=${2:?}; shift 2 ;;
    --admin-pass) ADMIN_PASS=${2:?}; shift 2 ;;
    --force)      FORCE=1; shift ;;
    --yes|-y)     ASSUME_YES=1; shift ;;
    -h|--help)    usage; exit 0 ;;
    *)            die "未知参数: $1（--help 看用法）" ;;
  esac
done

# ---------- 0. 环境检查 ----------
[ "$(id -u)" = "0" ] || die "请用 root 运行：sudo bash deploy.sh"
command -v systemctl >/dev/null 2>&1 || die "本脚本依赖 systemd；容器里请改用 Docker 部署（见 INSTALL.md 方式二）"

ask() { # ask <提示> <变量名> <默认值> <是否静默>
  local prompt=$1 var=$2 def=${3:-} secret=${4:-0} input=""
  if [ -n "$def" ]; then prompt="$prompt [$def]"; fi
  while :; do
    if [ "$secret" = "1" ]; then
      read -r -s -p "$prompt " input || die "读取输入失败"
      echo
    else
      read -r -p "$prompt " input || die "读取输入失败"
    fi
    [ -n "$input" ] || input=$def
    [ -n "$input" ] && break
    say "${c_red}不能为空${c_off}"
  done
  printf -v "$var" '%s' "$input"
}

# ---------- 1. 收集参数 ----------
CFG_PATH="$INSTALL_DIR/config.json"
UPGRADE=0
if [ -f "$CFG_PATH" ] && [ "$FORCE" = "0" ]; then
  UPGRADE=1
  step "检测到已有安装：$INSTALL_DIR"
  say "${c_dim}保留现有 config.json（含面板密码与 PVE 连接信息），只更新程序与前端页面。${c_off}"
  say "${c_dim}如需重配，加 --force 重跑。${c_off}"
fi

if [ "$UPGRADE" = "0" ]; then
  step "配置面板"
  if [ -z "$PVE_URL" ]; then
    if [ "$ASSUME_YES" = "1" ]; then die "非交互模式必须给 --pve"; fi
    ask "PVE 地址（形如 https://10.0.0.10:8006）" PVE_URL
  fi
  case "$PVE_URL" in
    http://*|https://*) ;;
    *) PVE_URL="https://$PVE_URL" ;;
  esac
  if [ "$ASSUME_YES" = "0" ]; then
    ask "PVE 账号" PVE_USER "root@pam"
    [ -n "$PVE_PASS" ] || ask "PVE 密码（root@pam 的登录密码，输入不回显）" PVE_PASS "" 1
    ask "面板监听端口" PORT "$PORT"
    [ -n "$ADMIN_PASS" ] || {
      ask "面板管理员新密码（登录面板用，至少 6 位）" ADMIN_PASS "" 1
      local_pw="$ADMIN_PASS"
      ask "再输一次" ADMIN_PASS "" 1
      [ "$ADMIN_PASS" = "$local_pw" ] || die "两次输入的密码不一致"
    }
  else
    [ -n "$PVE_PASS" ]  || die "非交互模式必须给 --pve-pass"
    [ -n "$ADMIN_PASS" ] || die "非交互模式必须给 --admin-pass"
  fi
  [ ${#ADMIN_PASS} -ge 6 ] || die "面板密码至少 6 位"
fi

# ---------- 2. 准备程序 ----------
step "准备程序文件"

# go 版本够不够（本项目要求 1.22+）；参数是 go 可执行文件路径
go_ok() {
  local v
  v=$("$1" version 2>/dev/null | awk '{print $3}') || return 1
  v=${v#go}; [ -n "$v" ] || return 1
  local major minor rest
  major=${v%%.*}; rest=${v#*.}; minor=${rest%%.*}
  [ "$major" -gt 1 ] && return 0
  [ "$minor" -ge 22 ]
}

GO_BIN=""
if command -v go >/dev/null 2>&1 && go_ok "$(command -v go)"; then
  GO_BIN=$(command -v go)
fi

# 装 Go：先试 apt（Debian/Ubuntu 自带包，走系统源最快），版本不够再拉官方压缩包
install_go() {
  if command -v apt-get >/dev/null 2>&1; then
    say "${c_dim}  用 apt 安装 golang-go …${c_off}"
    DEBIAN_FRONTEND=noninteractive apt-get update -qq >/dev/null 2>&1 || true
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq golang-go >/dev/null 2>&1 || true
    local g
    g=$(command -v go || true)
    if [ -n "$g" ] && go_ok "$g"; then GO_BIN=$g; return 0; fi
    say "${c_dim}  apt 的 Go 版本偏旧，改用官方压缩包 …${c_off}"
  fi
  local arch=amd64
  case "$(uname -m)" in aarch64|arm64) arch=arm64 ;; esac
  local ver=1.22.12 url
  for url in \
    "https://golang.google.cn/dl/go$ver.linux-$arch.tar.gz" \
    "https://go.dev/dl/go$ver.linux-$arch.tar.gz"; do
    say "${c_dim}  下载 $url${c_off}"
    if command -v curl >/dev/null 2>&1; then
      curl -fsSL --connect-timeout 10 -o /tmp/go.tgz "$url" || continue
    else
      wget -qT 10 -O /tmp/go.tgz "$url" || continue
    fi
    rm -rf /usr/local/go
    if tar -C /usr/local -xzf /tmp/go.tgz; then
      rm -f /tmp/go.tgz
      GO_BIN=/usr/local/go/bin/go
      if go_ok "$GO_BIN"; then return 0; fi
    fi
  done
  return 1
}

BIN_SRC=""
# 用 -f 而不是 -x：从 Release 下载的二进制、或 scp/sftp 传上来的，常常没有执行位
if [ -f "$SRC_DIR/$APP" ]; then
  BIN_SRC="$SRC_DIR/$APP"
  ok "使用同目录的预编译二进制 $APP（$(du -h "$BIN_SRC" | cut -f1)）"
else
  if [ -z "$GO_BIN" ]; then
    say "${c_dim}没找到 $APP 二进制，也没装 Go 1.22+。${c_off}"
    if [ "$ASSUME_YES" = "0" ]; then
      read -r -p "现在自动安装 Go 并编译？[Y/n] " ans || ans=y
      case "$ans" in [Nn]*) die "已取消。可自行装 Go（apt install golang-go），或把编译好的 $APP 放到脚本同目录。" ;; esac
    fi
    step "安装 Go 1.22（编译用，约 70MB）"
    install_go || die "自动安装 Go 失败（多半是这台机器连不上软件源）。
  三个办法任选：
    1) 先装 Go 1.22+ 再重跑：apt install -y golang-go（Debian 13 / Ubuntu 24.04 自带版本够新）
    2) 手动下二进制：在别的机器 go build 后把 pvekube 传到脚本同目录，重跑本脚本
    3) 改用 Docker：docker compose up -d（见 INSTALL.md 方式二）"
    ok "已安装 $("$GO_BIN" version | awk '{print $3}')"
  fi
  ok "开始编译（首次约 10 秒）"
  ( cd "$SRC_DIR" && CGO_ENABLED=0 "$GO_BIN" build -trimpath -ldflags='-s -w' -o "/tmp/$APP.build" ./cmd/server ) \
    || die "编译失败，可改用预编译二进制（把 $APP 放到脚本同目录）"
  BIN_SRC="/tmp/$APP.build"
fi
[ -d "$SRC_DIR/web/static" ] || die "缺少前端目录 web/static（请在仓库根目录运行本脚本）"

mkdir -p "$INSTALL_DIR"
install -m 0755 "$BIN_SRC" "$INSTALL_DIR/$APP"

# 升级时先保住已接入的 noVNC：下面会 rm -rf 整个 web 目录，
# 直接换掉的话，用户升级一次控制台就又坏了（源码目录里本来就没有 novnc）。
NOVNC_BACKUP=""
if [ -d "$INSTALL_DIR/web/static/novnc" ]; then
  NOVNC_BACKUP=$(mktemp -d)
  cp -r "$INSTALL_DIR/web/static/novnc" "$NOVNC_BACKUP/novnc"
fi

rm -rf "$INSTALL_DIR/web"
cp -r "$SRC_DIR/web" "$INSTALL_DIR/web"
mkdir -p "$INSTALL_DIR/data"
ok "已安装到 $INSTALL_DIR"

# 控制台（noVNC）：没有就装一个，装不上再提示手动处理。
# 之前只在系统已装 novnc 时才拷贝，缺了就悄悄留个空目录，控制台页面永远转圈看不出原因。
if [ ! -d "$INSTALL_DIR/web/static/novnc" ]; then
  if [ -n "$NOVNC_BACKUP" ] && [ -d "$NOVNC_BACKUP/novnc" ]; then
    cp -r "$NOVNC_BACKUP/novnc" "$INSTALL_DIR/web/static/novnc"
    ok "已保留原有的 noVNC 静态资源"
  elif [ ! -d /usr/share/novnc ]; then
    say "  正在安装 noVNC（网页控制台需要）…"
    if command -v apt-get >/dev/null 2>&1; then
      apt-get update -qq >/dev/null 2>&1 || true
      apt-get install -y -qq novnc >/dev/null 2>&1 || true
    fi
  fi
  if [ ! -d "$INSTALL_DIR/web/static/novnc" ] && [ -d /usr/share/novnc ]; then
    cp -r /usr/share/novnc "$INSTALL_DIR/web/static/novnc"
    ok "已接入 noVNC 静态资源（/usr/share/novnc）"
  fi
  if [ ! -d "$INSTALL_DIR/web/static/novnc" ]; then
    say "${c_dim}  noVNC 未装上，网页控制台暂不可用（不影响其它功能）${c_off}"
  fi
fi
[ -n "$NOVNC_BACKUP" ] && rm -rf "$NOVNC_BACKUP"

# ---------- 3. 写配置 ----------
json_escape() { printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'; }
if [ "$UPGRADE" = "0" ]; then
  step "生成 config.json"
  SALT=$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')
  HASH=$(printf '%s' "$SALT:$ADMIN_PASS" | sha256sum | awk '{print $1}')
  umask 077
  cat > "$CFG_PATH" <<EOF
{
  "listen": ":$PORT",
  "dataDir": "$INSTALL_DIR/data",
  "admin": {
    "username": "admin",
    "passwordHash": "$HASH",
    "salt": "$SALT"
  },
  "pve": {
    "name": "PVE 主机",
    "url": "$(json_escape "$PVE_URL")",
    "user": "$(json_escape "$PVE_USER")",
    "password": "$(json_escape "$PVE_PASS")",
    "tokenId": "",
    "tokenSecret": "",
    "insecureTLS": true
  }
}
EOF
  chmod 600 "$CFG_PATH"
  ok "已写入 $CFG_PATH（权限 600）"
else
  ok "沿用现有 $CFG_PATH"
fi

# ---------- 4. systemd ----------
step "注册系统服务"
cat > /etc/systemd/system/$APP.service <<EOF
[Unit]
Description=PveKube - Proxmox VE 管理面板
Documentation=https://gitee.com/cncsrf/PveKube
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=$INSTALL_DIR
ExecStart=$INSTALL_DIR/$APP -config $CFG_PATH
Restart=always
RestartSec=3
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable $APP >/dev/null 2>&1 || true
systemctl restart $APP

# 端口不是重启后立刻就在听：启动时先探一次 PVE（可能要等到超时）才开始 ListenAndServe，
# 所以按端口轮询而不是固定 sleep，否则会对着还没起来的端口打印地址。
LPORT=$(grep '"listen"' "$CFG_PATH" 2>/dev/null | grep -o '[0-9]\+' | head -1)
LPORT=${LPORT:-$PORT}
for _ in $(seq 1 20); do
  ss -lnt 2>/dev/null | grep -q ":$LPORT " && break
  sleep 1
done
if systemctl is-active --quiet $APP && ss -lnt 2>/dev/null | grep -q ":$LPORT "; then
  ok "服务已启动并在监听 $LPORT：systemctl status $APP"
else
  say "${c_red}服务没起来或端口 $LPORT 没在听，看日志：journalctl -u $APP -n 30 --no-pager${c_off}"
  exit 1
fi

# ---------- 5. 收尾 ----------
# hostname -I 在多网卡机器上会先给 libvirt / docker 网桥的地址，取默认路由的源地址更靠谱
IP=$(ip route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src") print $(i+1)}' | head -1)
[ -n "$IP" ] || IP=$(hostname -I 2>/dev/null | awk '{print $1}')
[ -n "$IP" ] || IP="<本机IP>"
step "安装完成"
say "  面板地址 : ${c_green}http://$IP:$LPORT${c_off}"
if [ "$UPGRADE" = "0" ]; then
  say "  登录账号 : admin"
  say "  登录密码 : 你刚才设置的面板密码（不是 PVE 密码）"
fi
say "  配置文   : $CFG_PATH（改完 systemctl restart $APP）"
say "  日志     : journalctl -u $APP -f"
[ -d "$INSTALL_DIR/web/static/novnc" ] || \
  say "\n${c_dim}提示：网页控制台需要 noVNC 静态文件，当前未能自动装上。${c_off}\n${c_dim}  装好后执行：apt install -y novnc && cp -r /usr/share/novnc $INSTALL_DIR/web/static/novnc${c_off}\n${c_dim}  或直接重跑本脚本，会自动安装并接入。${c_off}"
