package dev.hsync.android.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.ArrowBack
import androidx.compose.material.icons.filled.Article
import androidx.compose.material.icons.filled.CheckCircle
import androidx.compose.material.icons.filled.ErrorOutline
import androidx.compose.material.icons.filled.FolderOpen
import androidx.compose.material.icons.filled.Security
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material.icons.filled.Sync
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.hsync.android.HsyncApp
import dev.hsync.android.net.SyncSet
import dev.hsync.android.net.Tls
import dev.hsync.android.net.TrashEntry
import dev.hsync.android.storage.AppSettings
import dev.hsync.android.storage.SyncSetConfig
import dev.hsync.android.sync.ActivityLine
import dev.hsync.android.sync.SetStatus
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

private const val SCREEN_HOME = "home"
private const val SCREEN_SETTINGS = "settings"
private const val SCREEN_LOG = "log"
private const val SCREEN_TRASH = "trash"

private fun modeLabel(mode: String): String = when (mode) {
    "bidirectional" -> "双向同步"
    "read_only" -> "只读镜像"
    "upload_only" -> "仅上传备份"
    else -> mode
}

@Composable
fun AppRoot(app: HsyncApp, actions: UiActions) {
    val settings by app.engine.settingsStore.state.collectAsState()
    val statuses by app.engine.statuses.collectAsState()
    val activity by app.engine.activity.collectAsState()
    var screen by rememberSaveable { mutableStateOf(SCREEN_HOME) }
    var trashSetId by rememberSaveable { mutableStateOf("") }

    MaterialTheme(colorScheme = if (isSystemInDark()) darkColorScheme() else lightColorScheme()) {
        if (!settings.enrolled) {
            SetupScreen(app, actions)
            return@MaterialTheme
        }
        when (screen) {
            SCREEN_SETTINGS -> SettingsScreen(
                app = app,
                settings = settings,
                actions = actions,
                onBack = { screen = SCREEN_HOME },
                onLog = { screen = SCREEN_LOG },
            )
            SCREEN_LOG -> LogScreen(activity, onBack = { screen = SCREEN_HOME })
            SCREEN_TRASH -> TrashScreen(
                app = app,
                syncSetId = trashSetId,
                onBack = { screen = SCREEN_HOME },
                onChanged = actions::syncNow,
            )
            else -> HomeScreen(
                app = app,
                settings = settings,
                statuses = statuses,
                actions = actions,
                onSettings = { screen = SCREEN_SETTINGS },
                onLog = { screen = SCREEN_LOG },
                onTrash = { id ->
                    trashSetId = id
                    screen = SCREEN_TRASH
                },
            )
        }
    }
}

@Composable
private fun isSystemInDark(): Boolean =
    androidx.compose.foundation.isSystemInDarkTheme()

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun SetupScreen(app: HsyncApp, actions: UiActions) {
    var serverUrl by rememberSaveable { mutableStateOf(app.engine.settings.serverUrl) }
    var deviceName by rememberSaveable { mutableStateOf("") }
    var token by rememberSaveable { mutableStateOf("") }
    var error by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    var hasCert by remember { mutableStateOf(Tls.hasCustomCa(app)) }

    Scaffold(
        topBar = { TopAppBar(title = { Text("hsync 设备登记") }) },
    ) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .padding(20.dp)
                .verticalScroll(rememberScrollState()),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text("首次使用需要在服务端新增设备并获取一次性注册令牌。", fontSize = 13.sp, color = MaterialTheme.colorScheme.onSurfaceVariant)
            OutlinedTextField(
                value = serverUrl,
                onValueChange = { serverUrl = it },
                label = { Text("服务器地址") },
                placeholder = { Text("https://server.tailnet.ts.net:8443") },
                singleLine = true,
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = deviceName,
                onValueChange = { deviceName = it },
                label = { Text("设备名（与服务器注册名一致）") },
                singleLine = true,
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = token,
                onValueChange = { token = it },
                label = { Text("注册令牌") },
                singleLine = true,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password),
                modifier = Modifier.fillMaxWidth(),
            )

            Card(colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceVariant)) {
                Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Icon(Icons.Filled.Security, null)
                        Spacer(Modifier.width(8.dp))
                        Text(if (hasCert) "已导入自签名证书" else "未导入自签名证书", fontSize = 14.sp)
                    }
                    Text(
                        "服务器使用自签名证书时，需要先导入证书，否则连接会失败。",
                        fontSize = 12.sp,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedButton(onClick = actions::importCertificate) { Text("导入证书") }
                        if (hasCert) {
                            OutlinedButton(onClick = {
                                actions.clearCertificate()
                                hasCert = false
                            }) { Text("清除") }
                        }
                    }
                }
            }

            error?.let {
                Text(it, color = MaterialTheme.colorScheme.error, fontSize = 13.sp)
            }

            Button(
                onClick = {
                    busy = true
                    error = null
                    actions.enroll(serverUrl.trim(), token.trim(), deviceName.trim()) { err ->
                        busy = false
                        error = err
                        hasCert = Tls.hasCustomCa(app)
                    }
                },
                enabled = !busy && serverUrl.isNotBlank() && token.isNotBlank(),
                modifier = Modifier.fillMaxWidth(),
            ) {
                if (busy) {
                    CircularProgressIndicator(modifier = Modifier.height(18.dp).width(18.dp), strokeWidth = 2.dp)
                    Spacer(Modifier.width(8.dp))
                }
                Text("登记设备")
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun HomeScreen(
    app: HsyncApp,
    settings: AppSettings,
    statuses: Map<String, SetStatus>,
    actions: UiActions,
    onSettings: () -> Unit,
    onLog: () -> Unit,
    onTrash: (String) -> Unit,
) {
    var remote by remember { mutableStateOf<List<SyncSet>>(emptyList()) }
    var loading by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    val scope = rememberCoroutineScope()

    fun loadRemote() {
        loading = true
        scope.launch {
            val result = withContext(Dispatchers.IO) {
                runCatching { app.engine.api().syncSets() }
            }
            loading = false
            result.onSuccess { remote = it; error = null }
                .onFailure { error = it.message ?: "无法拉取同步集" }
        }
    }

    LaunchedEffect(settings.deviceId) { loadRemote() }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("hsync") },
                actions = {
                    IconButton(onClick = ::loadRemote) { Icon(Icons.Filled.Sync, "刷新") }
                    IconButton(onClick = onLog) { Icon(Icons.Filled.Article, "日志") }
                    IconButton(onClick = onSettings) { Icon(Icons.Filled.Settings, "设置") }
                },
            )
        },
    ) { padding ->
        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .padding(horizontal = 14.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            item {
                Card(Modifier.fillMaxWidth()) {
                    Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text(settings.deviceName.ifEmpty { "未知设备" }, fontWeight = FontWeight.SemiBold)
                        Text(settings.serverUrl, fontSize = 12.sp, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            Icon(
                                if (settings.paused) Icons.Filled.ErrorOutline else Icons.Filled.CheckCircle,
                                null,
                                tint = if (settings.paused) MaterialTheme.colorScheme.error else Color(0xFF2E7D32),
                            )
                            Spacer(Modifier.width(6.dp))
                            Text(if (settings.paused) "同步已暂停" else "同步运行中", fontSize = 13.sp)
                        }
                    }
                }
            }

            item {
                Row(
                    Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Button(onClick = actions::syncNow, modifier = Modifier.weight(1f)) {
                        Text("立即同步")
                    }
                    OutlinedButton(
                        onClick = { actions.setPaused(!settings.paused) },
                        modifier = Modifier.weight(1f),
                    ) {
                        Text(if (settings.paused) "恢复" else "暂停")
                    }
                }
            }

            error?.let {
                item {
                    Text(it, color = MaterialTheme.colorScheme.error, fontSize = 13.sp)
                }
            }

            if (settings.syncSets.isEmpty()) {
                item {
                    Text(
                        "还没有绑定任何同步集，从下方选择服务端同步集并指定手机上的目录。",
                        fontSize = 13.sp,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }

            items(settings.syncSets, key = { it.id }) { cfg ->
                val rs = remote.firstOrNull { it.id == cfg.id }
                val st = statuses[cfg.id]
                SyncSetCard(
                    cfg = cfg,
                    remote = rs,
                    status = st,
                    onRebind = { actions.chooseRoot(cfg.id) },
                    onRemove = { actions.removeSyncSet(cfg.id) },
                    onTrash = { onTrash(cfg.id) },
                )
            }

            val configured = settings.syncSets.map { it.id }.toSet()
            val available = remote.filterNot { configured.contains(it.id) }
            if (available.isNotEmpty()) {
                item {
                    Spacer(Modifier.height(6.dp))
                    Text("可添加的同步集", fontWeight = FontWeight.SemiBold, fontSize = 14.sp)
                }
                items(available, key = { "add-${it.id}" }) { rs ->
                    Card(Modifier.fillMaxWidth()) {
                        Row(
                            Modifier.padding(14.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Column(Modifier.weight(1f)) {
                                Text(rs.name, fontWeight = FontWeight.Medium)
                                Text(
                                    "${rs.id} · ${modeLabel(rs.mode)}",
                                    fontSize = 12.sp,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                            OutlinedButton(onClick = { actions.chooseRoot(rs.id) }) {
                                Icon(Icons.Filled.FolderOpen, null, modifier = Modifier.height(16.dp))
                                Spacer(Modifier.width(4.dp))
                                Text("选择目录")
                            }
                        }
                    }
                }
            }

            if (loading) {
                item {
                    Box(Modifier.fillMaxWidth().padding(16.dp), contentAlignment = Alignment.Center) {
                        CircularProgressIndicator(modifier = Modifier.height(22.dp).width(22.dp), strokeWidth = 2.dp)
                    }
                }
            }

            item { Spacer(Modifier.height(24.dp)) }
        }
    }
}

@Composable
private fun SyncSetCard(
    cfg: SyncSetConfig,
    remote: SyncSet?,
    status: SetStatus?,
    onRebind: () -> Unit,
    onRemove: () -> Unit,
    onTrash: () -> Unit,
) {
    Card(Modifier.fillMaxWidth()) {
        Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(remote?.name ?: cfg.id, fontWeight = FontWeight.SemiBold, modifier = Modifier.weight(1f))
                Text(
                    modeLabel(remote?.mode ?: status?.mode ?: ""),
                    fontSize = 11.sp,
                    color = MaterialTheme.colorScheme.primary,
                )
            }
            Text(cfg.id, fontSize = 11.sp, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Text(
                "本地目录：" + (status?.rootLabel?.ifEmpty { cfg.localRootUri } ?: cfg.localRootUri),
                fontSize = 12.sp,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            val state = status?.state ?: "idle"
            val line = when (state) {
                "syncing" -> buildString {
                    append(status?.current?.ifEmpty { "正在同步…" } ?: "正在同步…")
                    val pending = status?.pendingUploads ?: 0
                    if (pending > 0) append(" · 待传 ").append(pending)
                    val bps = status?.uploadBps ?: 0
                    if (bps > 0) append(" · ").append(sizeLabel(bps)).append("/s")
                    val done = status?.uploadBytes ?: 0
                    if (done > 0) append(" · 已传 ").append(sizeLabel(done))
                }
                "error" -> "错误：" + (status?.message ?: "")
                "paused" -> "已暂停"
                else -> {
                    val last = status?.lastSyncAt ?: 0
                    if (last > 0) "上次同步 " + timeLabel(last) else "尚未同步"
                }
            }
            Text(
                line,
                fontSize = 12.sp,
                color = when (state) {
                    "error" -> MaterialTheme.colorScheme.error
                    "syncing" -> MaterialTheme.colorScheme.primary
                    else -> MaterialTheme.colorScheme.onSurfaceVariant
                },
            )
            val active = status?.active.orEmpty()
            if (state == "syncing" && active.isNotEmpty()) {
                Column(
                    modifier = Modifier.fillMaxWidth(),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    active.take(5).forEach { t ->
                        Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                            Text(
                                t.path.substringAfterLast('/'),
                                fontSize = 12.sp,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            LinearProgressIndicator(
                                progress = {
                                    if (t.total > 0) (t.done.toFloat() / t.total).coerceIn(0f, 1f) else 0f
                                },
                                modifier = Modifier.fillMaxWidth().height(4.dp),
                            )
                            Text(
                                sizeLabel(t.done) + " / " + sizeLabel(t.total) +
                                    if (t.bps > 0) " · " + sizeLabel(t.bps) + "/s" else "",
                                fontSize = 11.sp,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                    if (active.size > 5) {
                        Text(
                            "… 另有 ${active.size - 5} 个文件正在上传",
                            fontSize = 11.sp,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
            }
            if ((status?.conflicts ?: 0) > 0) {
                Text(
                    "已产生 ${status!!.conflicts} 个冲突副本（文件名含 conflict）",
                    fontSize = 12.sp,
                    color = Color(0xFFB26A00),
                )
            }
            Row(horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                TextButton(onClick = onRebind) { Text("更换目录") }
                TextButton(onClick = onTrash) { Text("回收站") }
                TextButton(onClick = onRemove) { Text("移除") }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun SettingsScreen(
    app: HsyncApp,
    settings: AppSettings,
    actions: UiActions,
    onBack: () -> Unit,
    onLog: () -> Unit,
) {
    var hasCert by remember { mutableStateOf(Tls.hasCustomCa(app)) }
    var showReset by remember { mutableStateOf(false) }
    var ignoreTarget by remember { mutableStateOf<SyncSetConfig?>(null) }
    var ignoreText by remember { mutableStateOf("") }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("设置") },
                navigationIcon = {
                    IconButton(onClick = onBack) { Icon(Icons.Filled.ArrowBack, "返回") }
                },
            )
        },
    ) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .padding(16.dp)
                .verticalScroll(rememberScrollState()),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            SectionTitle("设备")
            Text("名称：${settings.deviceName}", fontSize = 14.sp)
            Text("ID：${settings.deviceId}", fontSize = 12.sp, fontFamily = FontFamily.Monospace)
            Text("服务器：${settings.serverUrl}", fontSize = 12.sp, color = MaterialTheme.colorScheme.onSurfaceVariant)

            HorizontalDivider()
            SectionTitle("TLS 证书")
            Text(
                if (hasCert) "已导入自定义证书" else "仅使用系统信任库",
                fontSize = 13.sp,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedButton(onClick = {
                    actions.importCertificate()
                    hasCert = Tls.hasCustomCa(app)
                }) { Text("导入证书") }
                if (hasCert) {
                    OutlinedButton(onClick = {
                        actions.clearCertificate()
                        hasCert = false
                    }) { Text("清除证书") }
                }
            }

            HorizontalDivider()
            SectionTitle("同步")
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text("启动时自动同步", modifier = Modifier.weight(1f))
                Switch(checked = settings.autoStart, onCheckedChange = actions::setAutoStart)
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text("暂停同步", modifier = Modifier.weight(1f))
                Switch(checked = settings.paused, onCheckedChange = actions::setPaused)
            }
            OutlinedButton(onClick = {
                actions.startSyncService()
                actions.syncNow()
            }) { Text("立即同步") }
            OutlinedButton(onClick = onLog) { Text("查看同步日志") }

            HorizontalDivider()
            SectionTitle("忽略规则（高级）")
            Text(
                "默认已忽略以 . 开头的隐藏文件/目录（如 .globalTrash）。每行一条，支持通配符：** 匹配多层目录，* 不跨目录。",
                fontSize = 12.sp,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (settings.syncSets.isEmpty()) {
                Text("尚未绑定同步集", fontSize = 13.sp, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            for (cfg in settings.syncSets) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Column(Modifier.weight(1f)) {
                        Text(cfg.id, fontSize = 13.sp)
                        Text(
                            if (cfg.ignore.isEmpty()) "未设置" else "${cfg.ignore.size} 条规则",
                            fontSize = 11.sp,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    TextButton(onClick = {
                        ignoreTarget = cfg
                        ignoreText = cfg.ignore.joinToString("\n")
                    }) { Text("编辑") }
                }
            }

            HorizontalDivider()
            SectionTitle("危险操作")
            Text(
                "重置设备会删除本机私钥并清空同步状态，需要重新登记；手机上的文件不会被删除。",
                fontSize = 12.sp,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            OutlinedButton(onClick = { showReset = true }) { Text("重置设备") }
        }
    }

    if (showReset) {
        AlertDialog(
            onDismissRequest = { showReset = false },
            title = { Text("重置设备？") },
            text = { Text("本机私钥将被删除，需要重新登记。") },
            confirmButton = {
                TextButton(onClick = {
                    showReset = false
                    actions.resetDevice()
                }) { Text("确认重置") }
            },
            dismissButton = {
                TextButton(onClick = { showReset = false }) { Text("取消") }
            },
        )
    }

    ignoreTarget?.let { cfg ->
        AlertDialog(
            onDismissRequest = { ignoreTarget = null },
            title = { Text("忽略规则 · ${cfg.id}") },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedTextField(
                        value = ignoreText,
                        onValueChange = { ignoreText = it },
                        label = { Text("每行一条规则") },
                        minLines = 6,
                        maxLines = 12,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
            },
            confirmButton = {
                TextButton(onClick = {
                    val patterns = ignoreText.split('\n')
                        .map { it.trim() }
                        .filter { it.isNotEmpty() }
                    actions.setIgnorePatterns(cfg.id, patterns)
                    ignoreTarget = null
                }) { Text("保存") }
            },
            dismissButton = {
                TextButton(onClick = { ignoreTarget = null }) { Text("取消") }
            },
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun TrashScreen(
    app: HsyncApp,
    syncSetId: String,
    onBack: () -> Unit,
    onChanged: () -> Unit,
) {
    var items by remember { mutableStateOf<List<TrashEntry>>(emptyList()) }
    var nextCursor by remember { mutableStateOf<String?>(null) }
    var loading by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    var restoreTarget by remember { mutableStateOf<TrashEntry?>(null) }
    var restorePath by remember { mutableStateOf("") }
    var purgeTarget by remember { mutableStateOf<TrashEntry?>(null) }
    val scope = rememberCoroutineScope()

    fun load(cursor: String?) {
        loading = true
        scope.launch {
            val result = withContext(Dispatchers.IO) {
                runCatching { app.engine.api().trashList(syncSetId, cursor) }
            }
            loading = false
            result.onSuccess { resp ->
                items = if (cursor == null) resp.items else items + resp.items
                nextCursor = resp.nextCursor
                error = null
            }.onFailure { error = it.message ?: "加载回收站失败" }
        }
    }

    fun restore(entry: TrashEntry, path: String) {
        scope.launch {
            val err = withContext(Dispatchers.IO) {
                runCatching { app.engine.api().restoreTrash(entry.id, path) }
                    .exceptionOrNull()?.let { it.message ?: "恢复失败" }
            }
            if (err == null) {
                items = items.filterNot { it.id == entry.id }
                app.engine.note("已恢复 ${entry.originalPath}")
                onChanged()
            } else {
                error = err
            }
        }
    }

    fun purge(entry: TrashEntry) {
        scope.launch {
            val err = withContext(Dispatchers.IO) {
                runCatching { app.engine.api().purgeTrash(entry.id) }
                    .exceptionOrNull()?.let { it.message ?: "删除失败" }
            }
            if (err == null) {
                items = items.filterNot { it.id == entry.id }
                app.engine.note("已彻底删除 ${entry.originalPath}")
            } else {
                error = err
            }
        }
    }

    LaunchedEffect(syncSetId) { load(null) }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("回收站") },
                navigationIcon = {
                    IconButton(onClick = onBack) { Icon(Icons.Filled.ArrowBack, "返回") }
                },
                actions = {
                    IconButton(onClick = { load(null) }) { Icon(Icons.Filled.Sync, "刷新") }
                },
            )
        },
    ) { padding ->
        Column(Modifier.fillMaxSize().padding(padding)) {
            error?.let {
                Text(
                    it,
                    color = MaterialTheme.colorScheme.error,
                    fontSize = 13.sp,
                    modifier = Modifier.padding(horizontal = 14.dp, vertical = 8.dp),
                )
            }
            if (items.isEmpty() && !loading) {
                Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    Text("回收站为空", color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            } else {
                LazyColumn(
                    modifier = Modifier.fillMaxSize().padding(horizontal = 14.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    items(items, key = { it.id }) { entry ->
                        Card(Modifier.fillMaxWidth()) {
                            Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                                Text(
                                    entry.originalPath,
                                    fontWeight = FontWeight.Medium,
                                    fontSize = 14.sp,
                                    maxLines = 2,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                Text(
                                    "v${entry.version} · ${sizeLabel(entry.size)} · 删除于 ${timeLabel(entry.createdAt * 1000)}",
                                    fontSize = 12.sp,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                                if (entry.expiresAt > 0) {
                                    Text(
                                        "保留至 ${timeLabel(entry.expiresAt * 1000)}",
                                        fontSize = 11.sp,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                }
                                Row(horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                                    TextButton(onClick = {
                                        restoreTarget = entry
                                        restorePath = entry.originalPath
                                    }) { Text("恢复") }
                                    TextButton(onClick = { purgeTarget = entry }) { Text("彻底删除") }
                                }
                            }
                        }
                    }
                    if (nextCursor != null) {
                        item {
                            Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
                                if (loading) {
                                    CircularProgressIndicator(
                                        modifier = Modifier.height(20.dp).width(20.dp),
                                        strokeWidth = 2.dp,
                                    )
                                } else {
                                    TextButton(onClick = { load(nextCursor) }) { Text("加载更多") }
                                }
                            }
                        }
                    }
                    item { Spacer(Modifier.height(20.dp)) }
                }
            }
        }
    }

    restoreTarget?.let { entry ->
        AlertDialog(
            onDismissRequest = { restoreTarget = null },
            title = { Text("恢复到哪个路径？") },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text("可修改路径；留空或保持原路径即可。", fontSize = 12.sp)
                    OutlinedTextField(
                        value = restorePath,
                        onValueChange = { restorePath = it },
                        label = { Text("目标路径") },
                        singleLine = true,
                    )
                }
            },
            confirmButton = {
                TextButton(onClick = {
                    val e = restoreTarget ?: return@TextButton
                    restoreTarget = null
                    restore(e, restorePath.trim())
                }) { Text("恢复") }
            },
            dismissButton = {
                TextButton(onClick = { restoreTarget = null }) { Text("取消") }
            },
        )
    }

    purgeTarget?.let { entry ->
        AlertDialog(
            onDismissRequest = { purgeTarget = null },
            title = { Text("彻底删除？") },
            text = { Text("${entry.originalPath} 将从服务端回收站永久删除，无法恢复。") },
            confirmButton = {
                TextButton(onClick = {
                    purgeTarget = null
                    purge(entry)
                }) { Text("删除") }
            },
            dismissButton = {
                TextButton(onClick = { purgeTarget = null }) { Text("取消") }
            },
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun LogScreen(activity: List<ActivityLine>, onBack: () -> Unit) {    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("同步日志") },
                navigationIcon = {
                    IconButton(onClick = onBack) { Icon(Icons.Filled.ArrowBack, "返回") }
                },
            )
        },
    ) { padding ->
        if (activity.isEmpty()) {
            Box(Modifier.fillMaxSize().padding(padding), contentAlignment = Alignment.Center) {
                Text("暂无日志", color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        } else {
            LazyColumn(
                modifier = Modifier.fillMaxSize().padding(padding).padding(horizontal = 12.dp),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                items(activity.reversed()) { line ->
                    Row(verticalAlignment = Alignment.Top) {
                        Text(
                            timeLabel(line.time),
                            fontSize = 11.sp,
                            fontFamily = FontFamily.Monospace,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier.width(64.dp),
                        )
                        Text(
                            line.message,
                            fontSize = 12.sp,
                            color = if (line.level == "error") MaterialTheme.colorScheme.error
                            else MaterialTheme.colorScheme.onSurface,
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun SectionTitle(text: String) {
    Text(text, fontWeight = FontWeight.SemiBold, fontSize = 15.sp)
}

private fun timeLabel(millis: Long): String =
    SimpleDateFormat("HH:mm:ss", Locale.getDefault()).format(Date(millis))

private fun sizeLabel(bytes: Long): String = when {
    bytes >= 1L shl 30 -> String.format(Locale.US, "%.2f GB", bytes / 1073741824.0)
    bytes >= 1L shl 20 -> String.format(Locale.US, "%.1f MB", bytes / 1048576.0)
    bytes >= 1L shl 10 -> String.format(Locale.US, "%.0f KB", bytes / 1024.0)
    else -> "$bytes B"
}
