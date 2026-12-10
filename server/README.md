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

**帮助**
```powershell
& $S -h
& $S device -h
& $S sync-set -h
```
个别参数名以 `-h` 输出为准，比如 `device revoke` 用的是 `--device` 还是 `--name`。

**运维**
- 备份：停服务后直接复制整个 `D:\hsync-runtime\data`
- 迁移：拷 `data` 目录 + exe 到新机器，改 `--addr` 和客户端 `server_url`
- 不要在服务端直接 `rm data\files` 下的文件，会与数据库不一致