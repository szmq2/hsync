## Server端常用操作

先设两个变量，后面直接用：

```powershell
$S='D:\hsync-runtime\bin\hsync-server.exe'
$D='D:\hsync-runtime\data'
```

**启动服务**

```powershell
& $S serve --data $D --addr 127.0.0.1:8443
```

**设备管理**
```powershell
# 新增设备，输出 token（只显示一次）
& $S device add --data $D --name pc

# 查看设备
& $S device list --data $D

# 吊销设备
& $S device revoke --data $D --device pc
```

**同步集**
```powershell
# 创建
& $S sync-set add --data $D --id photos --name Photos --root photos --mode bidirectional --delete-threshold 100

# 查看
& $S sync-set list --data $D

# 授权，可一次多个
& $S sync-set grant --data $D --device pc --sync-set photos,docs

# 撤销授权
& $S sync-set revoke --data $D --device pc --sync-set photos
```

`--mode` 可选 `bidirectional`、`read_only`、`upload_only`；`--root` 对应 `data\files\<root>`。

**Web 管理后台（/admin）**

首次使用必须先设置管理员密码（未设置时 `/admin` 返回 503，不可用）：

```powershell
# 交互式：按提示从标准输入读取密码
& $S admin set-password --data $D

# 非交互式（密码至少 8 位）
& $S admin set-password --data $D --password 'your-strong-password'
```

启动服务后访问 `http://127.0.0.1:8443/admin/`。后台功能：概览（设备/在线数、同步集、存储占用、回收站）、设备新增/吊销、同步集创建与模式修改、多设备授权/撤销、回收站恢复与永久删除（需二次确认）、按同步集浏览 `data/files`（列表/网格视图，图片懒加载缩略图）、在线预览图片/PDF/文本/Markdown（goldmark 渲染 + bluemonday 净化）/音频/视频（音视频支持 Range 拖动）并下载（Range）、最近变更，只读。

安全说明：
- 管理员独立登录，不复用设备 token；密码只保存 argon2id 哈希。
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

访问地址（示例主机名 `huawei.tail4aab7c.ts.net`，以 `tailscale status` 为准）：
- 管理后台：`https://huawei.tail4aab7c.ts.net/admin/`
- 客户端 `server_url`：`https://huawei.tail4aab7c.ts.net`（默认 443）

也可不用 serve，改用手动证书让服务端直接提供 TLS：

```powershell
tailscale cert huawei.tail4aab7c.ts.net
& $S serve --data $D --addr 0.0.0.0:8443 `
  --tls-cert huawei.tail4aab7c.ts.net.crt `
  --tls-key huawei.tail4aab7c.ts.net.key
```

`--addr 0.0.0.0:8443` 会同时在局域网可见，只想暴露给 Tailscale 时可改用本机 tailscale IP。推荐使用 `tailscale serve`，无需把监听地址改成非回环。

**帮助**
```powershell
& $S -h
& $S device -h
& $S sync-set -h
& $S admin -h
```
个别参数名以 `-h` 输出为准，比如 `device revoke` 用的是 `--device` 还是 `--name`。

**运维**
- 备份：停服务后直接复制整个 `D:\hsync-runtime\data`
- 迁移：拷 `data` 目录 + exe 到新机器，改 `--addr` 和客户端 `server_url`
- 不要在服务端直接 `rm data\files` 下的文件，会与数据库不一致