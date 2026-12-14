## 编译

本服务端为纯 Go 实现（SQLite 用 `modernc.org/sqlite`，无 CGO 依赖），管理后台静态资源和迁移 SQL 通过 `go:embed` 打入二进制，因此**产物是单文件，可任意交叉编译**，不需要目标平台的 C 工具链。

前置条件：安装 Go 1.26 或更高版本（以 `go.mod` 为准），`go version` 确认通过后，在 `server/` 目录下执行：

```bash
cd server
mkdir -p bin   # Windows: New-Item -ItemType Directory -Force bin
```

通用构建参数说明（所有平台通用）：

- `CGO_ENABLED=0`：关闭 CGO，确保交叉编译产物不依赖目标系统的 C 库。
- `-trimpath`：去掉二进制内的本机绝对路径。
- `-ldflags "-s -w"`：去掉符号表与调试信息，减小体积。
- `internal/admin/static` 与 `migrations/*.sql` 已 `go:embed`，产物无需额外拷贝目录。
- 验证：macOS/Linux 用 `file <产物>`；Windows 用 PowerShell 读前 4 字节（Mach-O 魔数为 `cf fa ed fe`，PE 为 `4d 5a`，ELF 为 `7f 45 4c 46`）。

### 在 Windows 上编译（PowerShell）

```powershell
cd server

# Windows amd64（本机 / 目标）
$env:CGO_ENABLED='0'; $env:GOOS='windows'; $env:GOARCH='amd64'
go build -trimpath -ldflags "-s -w" -o bin\hs.exe ./cmd/hsync-server

# Linux amd64 / arm64
$env:GOOS='linux'; $env:GOARCH='amd64'; go build -trimpath -ldflags "-s -w" -o bin\hs-linux-amd64 ./cmd/hsync-server
$env:GOARCH='arm64';           go build -trimpath -ldflags "-s -w" -o bin\hs-linux-arm64 ./cmd/hsync-server

# macOS arm64（Apple Silicon） / amd64（Intel）
$env:GOOS='darwin'; $env:GOARCH='arm64'; go build -trimpath -ldflags "-s -w" -o bin\hs-darwin-arm64 ./cmd/hsync-server
$env:GOARCH='amd64';           go build -trimpath -ldflags "-s -w" -o bin\hs-darwin-amd64 ./cmd/hsync-server
```

验证 macOS 产物：

```powershell
$b=[IO.File]::ReadAllBytes("$PWD\bin\hs-darwin-arm64")[0..3]
($b | % { $_.ToString('x2') }) -join ' '   # 输出 cf fa ed fe 即为 Mach-O 64 位
```

### 在 macOS 上编译（bash / zsh）

```bash
cd server
mkdir -p bin

# macOS arm64（本机 Apple Silicon）
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o bin/hs-darwin-arm64 ./cmd/hsync-server

# macOS amd64（Intel）
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o bin/hs-darwin-amd64 ./cmd/hsync-server

# Linux amd64 / arm64
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o bin/hs-linux-amd64 ./cmd/hsync-server
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o bin/hs-linux-arm64 ./cmd/hsync-server

# Windows amd64
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o bin/hs.exe ./cmd/hsync-server
```

验证产物：

```bash
file bin/hs-darwin-arm64   # Mach-O 64-bit executable arm64
file bin/hs-linux-amd64    # ELF 64-bit LSB executable, x86-64
file bin/hs.exe            # PE32+ executable (console) x86-64
```

### 编译后说明

- Go 支持任意 `GOOS`/`GOARCH` 组合的交叉编译，无需切换机器；唯一常见限制是 CGO，本项目已关闭，故全部目标均可直接生成。
- Linux/macOS 产物运行前需 `chmod +x <产物>`。
- 从非本机来源拷贝的 macOS 产物若被 Gatekeeper 拦截，执行 `xattr -d com.apple.quarantine <产物>`。
- Windows 产物 `.exe` 可直接运行。
- 运行方式见下文「Server端常用操作」与「macOS 运行」。

## Server端常用操作

服务端可执行文件名统一为 `hs`（Windows 为 `hs.exe`）；源码目录仍为 `cmd/hsync-server`。

先设两个变量，后面直接用：

```powershell
$S='D:\hsync-runtime\bin\hs.exe'
$D='D:\hsync-runtime\data'
```

**启动服务**

默认监听 `127.0.0.1:8443`；监听非回环地址时必须同时提供 `--tls-cert` 和 `--tls-key`，否则拒绝启动。

```powershell
& $S serve --data $D --addr 127.0.0.1:8443

# 其他常用参数
& $S serve --data $D `
  --trash-retention-days 30 `
  --trash-max-bytes 53687091200 `
  --upload-expiry-hours 24
```

**设备管理**
```powershell
# 新增设备，输出一次性注册令牌（只显示一次，填到客户端向导完成公钥登记）
& $S device add --data $D --name pc

# 查看设备
& $S device list --data $D

# 吊销设备（按设备名）
& $S device revoke --data $D --name pc

# 永久删除已吊销设备（未吊销会拒绝；同时清理其授权与未完成上传）
& $S device delete --data $D --name pc
```

**同步集**
```powershell
# 创建
& $S sync-set add --data $D --id photos --name Photos --root photos --mode bidirectional --delete-threshold 100

# 查看
& $S sync-set list --data $D

# 授权给一个设备，可一次多个同步集：逗号分隔
& $S sync-set grant --data $D --device pc --sync-set photos,docs

# 或重复 --sync-set（等价写法）
& $S sync-set grant --data $D --device pc --sync-set photos --sync-set docs

# 可选：给客户端一个本地路径提示
& $S sync-set grant --data $D --device pc --sync-set photos --local-hint 'D:\sync\photos'

# 撤销授权（一次一个同步集）
& $S sync-set revoke --data $D --device pc --sync-set photos
```

`--mode` 可选 `bidirectional`、`read_only`、`upload_only`；`--root` 对应 `data\files\<root>`。

- `--root` 会做规范化并限制在 `data/files` 内；拒绝绝对路径、盘符、`..` 逃逸。
- 新 root 不能与已有同步集 root 相同或互为父子目录，冲突时会提示冲突的同步集 ID。
- 空 root 表示整个 `data/files`，只允许在还没有任何其他同步集时创建。

**Web 管理后台（/admin）**

首次使用必须先设置管理员密码（未设置时 `/admin` 返回 503，不可用）：

```powershell
# 交互式：按提示从标准输入读取密码
& $S admin set-password --data $D

# 非交互式（密码至少 8 位）
& $S admin set-password --data $D --password 'your-strong-password'
```

启动服务后访问 `http://127.0.0.1:8443/admin/`（启用 TLS 时改为 `https://`）。后台功能：概览（设备/在线数、同步集、存储占用、回收站）、设备新增/吊销、同步集创建与模式修改、多设备授权/撤销、回收站恢复与永久删除（需二次确认）、按同步集浏览 `data/files`（列表/网格视图，图片懒加载缩略图）、在线预览图片/PDF/文本/Markdown（goldmark 渲染 + bluemonday 净化）/音频/视频（音视频支持 Range 拖动）并下载（Range）、最近变更，只读。

安全说明：
- 管理员独立登录，不复用设备密钥；密码只保存 argon2id 哈希。
- 登录后使用 HttpOnly、SameSite=Strict 的 session cookie；所有写操作校验 `X-CSRF-Token`。
- 登录失败限速（同一来源 15 分钟 5 次）。
- 会话保存在内存中，重启服务或重新执行 `admin set-password` 后需要重新登录。
- 文件浏览/下载严格限制在同步集 root 内，拒绝 `..`、绝对路径、盘符、符号链接/junction 跳出。

**通过 Tailscale 暴露（HTTPS）**

服务端继续只监听 `127.0.0.1:8443`，由 Tailscale 终结 TLS：

```powershell
# 在服务端机器上执行；首次会自动申请 ts.net 证书
tailscale serve --bg http://127.0.0.1:8443

# 查看映射
tailscale serve status

# 关闭映射
tailscale serve reset
```

访问地址（示例主机名 `<server>.<tailnet>.ts.net`，以 `tailscale status` 为准）：
- 管理后台：`https://<server>.<tailnet>.ts.net/admin/`
- 客户端 `server_url`：`https://<server>.<tailnet>.ts.net`（默认 443）

也可不用 serve，改用手动证书让服务端直接提供 TLS（`--tls-cert` 与 `--tls-key` 必须同时提供）：

```powershell
tailscale cert <server>.<tailnet>.ts.net
& $S serve --data $D --addr 0.0.0.0:8443 `
  --tls-cert <server>.<tailnet>.ts.net.crt `
  --tls-key <server>.<tailnet>.ts.net.key
```

`--addr 0.0.0.0:8443` 会同时在局域网可见，只想暴露给 Tailscale 时可改用本机 tailscale IP。未提供 TLS 时只能监听回环地址；推荐使用 `tailscale serve`，无需把监听地址改成非回环。

**通过 Cloudflare Tunnel 暴露（HTTPS）**

完整操作见 [deploy/cloudflare-tunnel.md](../deploy/cloudflare-tunnel.md)（macOS 服务端、Homebrew cloudflared、HTTP/2 参数、故障排查与回滚）。

**macOS 运行（服务端）**

macOS 使用 POSIX 路径，没有盘符；二进制和 data 目录建议放在 `$HOME` 下：

```bash
cd ~/hsync/server
mkdir -p bin
go build -o bin/hs ./cmd/hsync-server

S="$HOME/hsync-runtime/bin/hs"
D="$HOME/hsync-runtime/data"
mkdir -p "$(dirname "$S")" "$D"
cp bin/hs "$S"
chmod +x "$S"
xattr -d com.apple.quarantine "$S" 2>/dev/null || true

"$S" serve --data "$D" --addr 127.0.0.1:8443

# 其余命令同样用 "$S" 和 "$D"
"$S" device add --data "$D" --name mac
```

- Apple Silicon 本机编译即可；从其他机器交叉编译用 `GOOS=darwin GOARCH=arm64`，Intel Mac 用 `GOARCH=amd64`。
- 从网络下载的二进制若被 Gatekeeper 拦截，执行上面的 `xattr -d com.apple.quarantine`；路径含空格时整段加引号。
- macOS 默认 APFS 大小写不敏感；服务端的 root 重叠检查只在 Windows 下按大小写不敏感比较，macOS 上请自行避免创建仅大小写不同的 root（如 `Photos` 与 `photos`），否则会落到同一目录。建议 root 统一使用小写。

**帮助**
```powershell
& $S -h
& $S device add -h
& $S device revoke -h
& $S device delete -h
& $S sync-set add -h
& $S sync-set grant -h
& $S admin set-password -h
```
子命令的 `-h` 需放在具体动作后（如 `device revoke -h`），`device -h` 不会显示帮助。注意 `device revoke` 使用 `--name`，`sync-set grant/revoke` 使用 `--device`。

**运维**
- 备份：停服务后直接复制整个 `D:\hsync-runtime\data`
- 迁移：拷 `data` 目录 + exe 到新机器，改 `--addr` 和客户端 `server_url`
- 不要在服务端直接 `rm data\files` 下的文件，会与数据库不一致