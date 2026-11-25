#!/usr/bin/env bash
# RouteMind · 让 VPS 经 Cloudflare Tunnel 接入（被封 IP 的 VPS 也能用）
#
# 做什么：
#   1. 在 /opt/routemind 里单独装一个 Xray，只监听本机端口（vless + ws），不对外开端口。
#   2. 装 cloudflared，由 VPS 主动连到 Cloudflare，把 $HOST 指到上面的本机端口。
#   3. 用独立的服务名 routemind-xray / routemind-cloudflared，**不碰 VPS 上原有的任何设置**。
#
# 用法：把下面 4 个占位符换成真实值后整段粘贴到 VPS 的 root 终端里运行。
#       仓库里只放占位符，真实的 UUID 不入库（项目约束：不存节点凭据）。
#
# 卸载（完全还原）：
#   systemctl disable --now routemind-xray routemind-cloudflared
#   rm -f /etc/systemd/system/routemind-*.service && systemctl daemon-reload
#   rm -rf /opt/routemind
#   （Cloudflare 后台的隧道和 DNS 记录可以手动删除）

set -euo pipefail

HOST="__HOST__"           # 例如 cf-vpsa.alaxee.cc（必须是托管在 Cloudflare 上的域名的子域名）
UUID="__UUID__"
WSPATH="__WSPATH__"       # 例如 /abc123（以 / 开头）
PORT="__PORT__"           # 本机端口，例如 20000-60000 之间任选
TUNNEL_NAME="routemind-vpsa"
DIR=/opt/routemind

say() { echo -e "\n\033[1;32m==> $*\033[0m"; }
die() { echo -e "\n\033[1;31m[失败] $*\033[0m"; exit 1; }

[ "$(id -u)" = 0 ] || die "请先切换到 root：输入 sudo -i 回车，然后重新粘贴"
case "$(uname -m)" in
  x86_64|amd64)  XA=64;        CA=amd64 ;;
  aarch64|arm64) XA=arm64-v8a; CA=arm64 ;;
  *) die "不支持的 CPU 架构：$(uname -m)" ;;
esac
command -v systemctl >/dev/null || die "这台机器没有 systemd，脚本不适用"

say "1/6 安装基础工具"
if command -v apt-get >/dev/null; then
  apt-get update -qq >/dev/null && apt-get install -y -qq curl unzip ca-certificates >/dev/null
elif command -v dnf >/dev/null; then
  dnf install -y -q curl unzip ca-certificates >/dev/null
elif command -v yum >/dev/null; then
  yum install -y -q curl unzip ca-certificates >/dev/null
fi
mkdir -p "$DIR"

say "2/6 安装 Xray（独立目录 $DIR，不影响原有设置）"
curl -fsSL -o /tmp/rm-xray.zip "https://github.com/XTLS/Xray-core/releases/latest/download/Xray-linux-$XA.zip" \
  || die "下载 Xray 失败（检查 VPS 能否访问 github.com）"
unzip -oq /tmp/rm-xray.zip xray -d "$DIR" && chmod +x "$DIR/xray"
cat > "$DIR/xray.json" <<EOF
{
  "log": { "loglevel": "warning" },
  "inbounds": [{
    "listen": "127.0.0.1",
    "port": $PORT,
    "protocol": "vless",
    "settings": { "clients": [{ "id": "$UUID" }], "decryption": "none" },
    "streamSettings": { "network": "ws", "wsSettings": { "path": "$WSPATH" } },
    "sniffing": { "enabled": true, "destOverride": ["http", "tls", "quic"] }
  }],
  "outbounds": [
    { "protocol": "freedom", "tag": "direct" },
    { "protocol": "blackhole", "tag": "block" }
  ]
}
EOF
"$DIR/xray" run -test -c "$DIR/xray.json" >/dev/null 2>&1 || die "Xray 配置自检失败"
cat > /etc/systemd/system/routemind-xray.service <<EOF
[Unit]
Description=RouteMind Xray (via Cloudflare Tunnel)
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=$DIR/xray run -c $DIR/xray.json
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now routemind-xray >/dev/null 2>&1
systemctl restart routemind-xray

say "3/6 安装 cloudflared"
curl -fsSL -o "$DIR/cloudflared" "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-$CA" \
  || die "下载 cloudflared 失败"
chmod +x "$DIR/cloudflared"
CF="$DIR/cloudflared"

say "4/6 授权 Cloudflare"
if [ ! -f /root/.cloudflared/cert.pem ]; then
  echo "------------------------------------------------------------------"
  echo " 下面马上会出现一个以 https://dash.cloudflare.com/argotunnel 开头的网址："
  echo "   ① 复制整个网址，用电脑浏览器打开（Clash Party 保持开着）"
  echo "   ② 登录 Cloudflare，点你的域名，再点 Authorize（授权）"
  echo "   ③ 浏览器显示成功后，回到这里，它会自动继续，不用按任何键"
  echo "------------------------------------------------------------------"
  "$CF" tunnel login
fi
[ -f /root/.cloudflared/cert.pem ] || die "没有完成授权，请重新运行脚本"

say "5/6 创建隧道并绑定 $HOST"
# 输出是缩进 JSON（"id": "..."），第一条 id 就是隧道 ID
tunnel_id() { "$CF" tunnel list -o json -n "$TUNNEL_NAME" 2>/dev/null | grep -oE '"id": *"[0-9a-f-]{36}"' | head -1 | grep -oE '[0-9a-f-]{36}'; }
TID="$(tunnel_id || true)"
if [ -z "$TID" ]; then
  "$CF" tunnel create "$TUNNEL_NAME" >/dev/null || die "创建隧道失败"
  TID="$(tunnel_id || true)"
fi
[ -n "$TID" ] || die "找不到隧道 ID"
CRED="/root/.cloudflared/$TID.json"
[ -f "$CRED" ] || die "找不到隧道凭据 $CRED。请在 Cloudflare 后台删掉名为 $TUNNEL_NAME 的隧道后重新运行"
if ! "$CF" tunnel route dns "$TUNNEL_NAME" "$HOST" 2>/tmp/rm-dns.log; then
  if grep -qi "already" /tmp/rm-dns.log; then
    echo "  $HOST 的 DNS 记录已存在。如果它是之前运行本脚本建的，可以忽略；"
    echo "  如果是你自己别的用途的记录，请告诉我，换一个名字。"
  else
    cat /tmp/rm-dns.log; die "绑定域名失败"
  fi
fi
cat > "$DIR/cloudflared.yml" <<EOF
tunnel: $TID
credentials-file: $CRED
ingress:
  - hostname: $HOST
    service: http://127.0.0.1:$PORT
  - service: http_status:404
EOF
cat > /etc/systemd/system/routemind-cloudflared.service <<EOF
[Unit]
Description=RouteMind cloudflared tunnel
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=$CF --no-autoupdate --config $DIR/cloudflared.yml tunnel run
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now routemind-cloudflared >/dev/null 2>&1
systemctl restart routemind-cloudflared

say "6/6 自检（约 20 秒）"
sleep 15
X="$(systemctl is-active routemind-xray || true)"
C="$(systemctl is-active routemind-cloudflared || true)"
CODE="$(curl -s -o /dev/null -m 10 -w '%{http_code}' "https://$HOST$WSPATH" || true)"
echo "  Xray 服务：$X"
echo "  隧道服务：$C"
echo "  经 Cloudflare 访问：HTTP $CODE（400 或 404 = 正常；530 / 502 / 000 = 还没通）"
if [ "$X" = active ] && [ "$C" = active ] && { [ "$CODE" = 400 ] || [ "$CODE" = 404 ]; }; then
  echo -e "\n\033[1;32m全部完成 ✅ 把这一屏截图发回来就行。\033[0m"
else
  echo -e "\n\033[1;33m服务已装好，但自检没完全通过（新域名有时要等 1～2 分钟生效）。\033[0m"
  echo "  过两分钟再运行这一行检查：curl -s -o /dev/null -w '%{http_code}\n' https://$HOST$WSPATH"
  echo "  把这一屏截图发回来。"
fi
