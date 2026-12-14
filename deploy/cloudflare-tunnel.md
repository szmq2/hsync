# 通过 Cloudflare Tunnel 暴露 hsync 服务端（macOS）

> 适用环境：macOS 服务端，Homebrew 安装 `cloudflared`，`hs serve` 监听 `127.0.0.1:8443`，域名已托管在 Cloudflare。

## 1. 架构与前提

```text
客户端 hs
   │ HTTPS 443
   ▼
Cloudflare 边缘（TLS、可选 Access/WAF）
   │ 隧道（出站连接，无需开放路由器端口）
   ▼
cloudflared（macOS launchd 服务）
   │ HTTP
   ▼
hs serve 127.0.0.1:8443
```

前提：

- 一个托管在 Cloudflare 的域名（NS 已指向 Cloudflare）。
- macOS 上 `hs serve` 正常运行，默认只监听回环地址。
- 已安装 Homebrew。
- 已执行 `hs admin set-password` 设置管理后台密码。
- 不需要在路由器上做端口映射。

## 2. Cloudflare Zero Trust 后台配置

1. 登录 Cloudflare Zero Trust。
2. 进入 **Networks → Tunnels**。
3. 新建隧道（Cloudflared 类型，名称如 `hsync`），或选择已有隧道。
4. 在 **Public Hostname** 中添加：
   - Subdomain：`hsync`
   - Domain：你的域名，例如 `example.com`
   - Path：留空
   - Service：`HTTP`
   - URL：`localhost:8443`
5. 保存后 Cloudflare 会自动创建 DNS 记录。

配置完成后的访问地址：

| 用途 | 地址 |
| --- | --- |
| 客户端 `server_url` | `https://hsync.example.com` |
| 管理后台 | `https://hsync.example.com/admin/` |

对外地址**不带 8443**；`8443` 只出现在隧道后台的 Service URL（`localhost:8443`）中。若 `localhost` 被解析到 `::1` 而 `hs` 只监听 IPv4，导致 502，可把 Service URL 改成 `127.0.0.1:8443`。

客户端配置示例：

```toml
[device]
name = "mac-client"
server_url = "https://hsync.example.com"
device_id = "<登记后向导写入>"
private_key_file = "device.key"
```

## 3. 安装 cloudflared 服务

```bash
brew install cloudflared
cloudflared --version
```

`--token-file` 需要 cloudflared `2025.4.0` 或更高版本。`2026.7.2` 起，`service install <token>` 会把 token 写入下述 token 文件并用 `--token-file` 启动；更早版本可能需要手动创建。如果版本过旧：

```bash
brew upgrade cloudflared
```

使用后台提供的隧道 token 安装为系统服务（LaunchDaemon）：

```bash
sudo cloudflared service install <TUNNEL_TOKEN>
```

安装后确认两个路径：

```bash
# 隧道 token 文件
sudo ls -l "/Library/Application Support/com.cloudflare.cloudflared/token"
sudo wc -c "/Library/Application Support/com.cloudflare.cloudflared/token"

# launchd plist
sudo ls -l /Library/LaunchDaemons/com.cloudflare.cloudflared.plist
```

预期：

- token 文件存在、非 0 字节、权限 `0600`、属主 `root`。
- plist 存在，Label 为 `com.cloudflare.cloudflared`。

如果 token 文件不存在（旧版安装器可能把 token 直接写在 plist 里），手动创建：

```bash
sudo mkdir -p "/Library/Application Support/com.cloudflare.cloudflared"
printf 'Paste tunnel token: '
read -rs TUNNEL_TOKEN
echo
printf '%s' "$TUNNEL_TOKEN" | sudo tee "/Library/Application Support/com.cloudflare.cloudflared/token" >/dev/null
sudo chown root:wheel "/Library/Application Support/com.cloudflare.cloudflared/token"
sudo chmod 600 "/Library/Application Support/com.cloudflare.cloudflared/token"
unset TUNNEL_TOKEN
```

不要用 `echo` 追加换行；token 文件内容应只有 token 本身。

## 4. 关键启动参数

先备份 plist：

```bash
sudo cp /Library/LaunchDaemons/com.cloudflare.cloudflared.plist \
        /Library/LaunchDaemons/com.cloudflare.cloudflared.plist.bak
```

停止并卸载当前服务，便于安全修改：

```bash
sudo launchctl bootout system/com.cloudflare.cloudflared 2>/dev/null || true
sudo nano /Library/LaunchDaemons/com.cloudflare.cloudflared.plist
```

把 `ProgramArguments` 调整为以下顺序：

```xml
<key>ProgramArguments</key>
<array>
  <string>/opt/homebrew/bin/cloudflared</string>
  <string>tunnel</string>
  <string>run</string>
  <string>--protocol</string>
  <string>http2</string>
  <string>--edge-ip-version</string>
  <string>4</string>
  <string>--token-file</string>
  <string>/Library/Application Support/com.cloudflare.cloudflared/token</string>
</array>
```

注意：

- 如果原 `ProgramArguments` 里还有 `--no-autoupdate` 等参数，保留它们，只调整 `tunnel`、`run` 和下面三个参数的位置。
- 如果原数组是 `--token <值>`，改成 `--token-file <路径>`，并确认 token 文件已按上一节创建。
- Apple Silicon 的 Homebrew 二进制通常是 `/opt/homebrew/bin/cloudflared`；Intel Mac 可能是 `/usr/local/bin/cloudflared`。以 `which cloudflared` 为准。
- **`--token-file` 必须跟在 `run` 之后**。放到 `tunnel` 和 `run` 之间会报类似 `requires the ID or name` 的错误，cloudflared 会把参数误认为隧道标识。
- 推荐的完整顺序是：`tunnel run --protocol http2 --edge-ip-version 4 --token-file <路径>`。
- `--protocol http2` 让隧道走 TCP，绕开 UDP/QUIC 的 MTU 和丢包问题；`--edge-ip-version 4` 避免损坏的 IPv6 路径。

校验 plist：

```bash
sudo plutil -lint /Library/LaunchDaemons/com.cloudflare.cloudflared.plist
```

## 5. 生效与验证

重新加载 plist 并启动：

```bash
sudo launchctl bootstrap system /Library/LaunchDaemons/com.cloudflare.cloudflared.plist
sudo launchctl kickstart -k system/com.cloudflare.cloudflared
```

如果只是重启现有服务，可直接：

```bash
sudo launchctl kickstart -k system/com.cloudflare.cloudflared
```

确认进程参数已生效：

```bash
ps auxww | grep '[c]loudflared'
```

输出中应能看到：

```text
tunnel run --protocol http2 --edge-ip-version 4 --token-file /Library/Application Support/com.cloudflare.cloudflared/token
```

也可以查看 launchd 记录：

```bash
sudo launchctl print system/com.cloudflare.cloudflared | sed -n '1,80p'
```

日志路径：

```bash
tail -f /Library/Logs/com.cloudflare.cloudflared.out.log
tail -f /Library/Logs/com.cloudflare.cloudflared.err.log
```

验证隧道与同步：

```bash
curl -I https://hsync.example.com/
```

应返回 Cloudflare/应用响应，而不是 502/1033。

上传速度对比（本环境实测，仅作排查参考）：

| 配置 | 大文件上传速度 |
| --- | --- |
| 默认 QUIC（UDP） | 约 10 KB/s |
| `--protocol http2 --edge-ip-version 4` | 约 3 MB/s |

这是隧道层退化，不是宽带或 hsync 代码问题：QUIC 走 UDP，链路 MTU 异常、PMTUD 黑洞或丢包会导致严重降速；HTTP/2 走 TCP，对这类链路更稳，强制 IPv4 也能避开有问题的 IPv6 路径。

建议用 50–100 MB 文件、`hs sync --once` 实测前后速度，不要用大量小文件判断。

## 6. 常见故障

| 现象 | 可能原因 | 处理 |
| --- | --- | --- |
| `Failed to read token file` / 启动即认证失败 | token 文件不存在、0 字节、路径写错 | `sudo wc -c` 检查；从后台重新复制 token；用 `printf` 写入并 `chmod 600` |
| `Bootstrap failed: 5: Input/output error` | plist XML 损坏、二进制路径错误、job 已加载 | `plutil -lint`；确认 `/opt/homebrew/bin/cloudflared` 存在；先 `bootout` 再 `bootstrap` |
| 服务启动后立即退出 | token 失效、架构不匹配、参数顺序错误 | 手动执行同一条 `tunnel run ...` 看报错；`file $(which cloudflared)` 检查架构；确认 `--token-file` 在 `run` 后 |
| 客户端 401 | 设备密钥未登记/已吊销，或时间偏差超过 5 分钟；被 Cloudflare Access 拦截时通常是 302/403 | `hs device list` 确认 `enrolled=yes`；必要时重建设备并重新登记；校对客户端时钟；检查 Access 策略 |
| 客户端报 `http://` 非回环被拒 | 客户端禁止明文 HTTP 连接非回环主机 | 外部地址使用 `https://hsync.example.com`；仅本机测试可用 `http://127.0.0.1:8443` |
| 地址访问失败/证书异常 | 对外地址误带 `8443` | 客户端和后台都用 `https://hsync.example.com`，不要加端口 |

补充排查：

```bash
# 手动前台运行，直接看错误
sudo /opt/homebrew/bin/cloudflared tunnel run \
  --protocol http2 --edge-ip-version 4 \
  --token-file "/Library/Application Support/com.cloudflare.cloudflared/token"

# 确认服务是否已加载
sudo launchctl print system/com.cloudflare.cloudflared
```

## 7. 回滚

优先恢复备份：

```bash
sudo cp /Library/LaunchDaemons/com.cloudflare.cloudflared.plist.bak \
        /Library/LaunchDaemons/com.cloudflare.cloudflared.plist
sudo launchctl bootout system/com.cloudflare.cloudflared 2>/dev/null || true
sudo launchctl bootstrap system /Library/LaunchDaemons/com.cloudflare.cloudflared.plist
sudo launchctl kickstart -k system/com.cloudflare.cloudflared
```

也可以只去掉新增的两个参数（保留 `run` 后的 `--token-file`）：

```xml
<!-- 删除这四行 -->
<string>--protocol</string>
<string>http2</string>
<string>--edge-ip-version</string>
<string>4</string>
```

然后重新加载并 kickstart：

```bash
sudo plutil -lint /Library/LaunchDaemons/com.cloudflare.cloudflared.plist
sudo launchctl bootout system/com.cloudflare.cloudflared 2>/dev/null || true
sudo launchctl bootstrap system /Library/LaunchDaemons/com.cloudflare.cloudflared.plist
sudo launchctl kickstart -k system/com.cloudflare.cloudflared
```

回滚后用 `ps auxww | grep '[c]loudflared'` 确认参数已消失。

## 8. 安全提醒

- 必须通过 `hs admin set-password` 设置强密码，不要使用默认或弱密码；管理后台只暴露在可信范围内。
- 可选启用 Cloudflare Access，但建议只保护 `/admin*` 路径，或给管理后台单独一个主机名。当前同步客户端不会走浏览器登录，也无法自动附加 Access 服务令牌；如果整个 `hsync.example.com` 都被交互式 Access 保护，客户端会收到登录页、302 或 403。
- 隧道 token 等同于隧道凭据：token 文件保持 `0600`、属主 `root`，不要提交到仓库或放进同步目录；如果 `service install` 命令进入过 shell 历史，建议清理历史并在后台轮换 token。
- 可配合 Cloudflare WAF、速率限制和访问日志，限制管理后台的来源 IP 或地区。

## 参考

- [Cloudflare Tunnel run parameters](https://developers.cloudflare.com/tunnel/advanced/run-parameters/)
- [Run cloudflared as a service on macOS](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/do-more-with-tunnels/local-management/as-a-service/macos/)
- [Cloudflare Tunnel tokens](https://developers.cloudflare.com/tunnel/reference/tunnel-tokens/)
