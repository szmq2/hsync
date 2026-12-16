package dev.hsync.android

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.content.ContextCompat
import androidx.lifecycle.lifecycleScope
import dev.hsync.android.crypto.DeviceKey
import dev.hsync.android.net.ApiClient
import dev.hsync.android.net.Tls
import dev.hsync.android.storage.AppSettings
import dev.hsync.android.storage.SyncSetConfig
import dev.hsync.android.ui.AppRoot
import dev.hsync.android.ui.UiActions
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

class MainActivity : ComponentActivity(), UiActions {

    private val app: HsyncApp get() = application as HsyncApp

    private var pendingSyncSetId: String? = null

    private val pickTree = registerForActivityResult(ActivityResultContracts.OpenDocumentTree()) { uri ->
        val id = pendingSyncSetId
        pendingSyncSetId = null
        if (uri == null || id == null) return@registerForActivityResult
        runCatching {
            contentResolver.takePersistableUriPermission(
                uri,
                Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION,
            )
        }
        // 换绑目录后需要重新建立全量基线
        app.engine.stateStore.delete(id)
        app.engine.settingsStore.update { cur ->
            cur.copy(
                syncSets = cur.syncSets.filterNot { it.id == id } +
                    SyncSetConfig(id, uri.toString(), ignore = AppSettings.DEFAULT_IGNORE),
            )
        }
        app.engine.note("已绑定同步集 $id 的本地目录")
        startSyncService()
    }

    private val pickCert = registerForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        if (uri == null) return@registerForActivityResult
        lifecycleScope.launch {
            val ok = withContext(Dispatchers.IO) {
                runCatching {
                    Tls.importCa(this@MainActivity, uri)
                    app.engine.invalidateApi()
                }.onFailure { app.engine.note("证书导入失败：${it.message}", "error") }.isSuccess
            }
            if (ok) app.engine.note("证书已导入")
        }
    }

    private val requestNotifications =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS) !=
            PackageManager.PERMISSION_GRANTED
        ) {
            requestNotifications.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
        setContent { AppRoot(app, this) }
        applyDefaultIgnoreOnce()
        if (app.engine.settings.autoStart && app.engine.settings.enrolled) {
            startSyncService()
        }
    }

    /** 一次性把隐藏文件忽略规则合并进已有同步集；之后用户可自行增删。 */
    private fun applyDefaultIgnoreOnce() {
        if (app.engine.settings.ignoreDefaultsApplied) return
        if (app.engine.settings.syncSets.isEmpty()) {
            app.engine.settingsStore.update { it.copy(ignoreDefaultsApplied = true) }
            return
        }
        app.engine.settingsStore.update { cur ->
            cur.copy(
                syncSets = cur.syncSets.map { cfg ->
                    cfg.copy(ignore = (cfg.ignore + AppSettings.DEFAULT_IGNORE).distinct())
                },
                ignoreDefaultsApplied = true,
            )
        }
        app.engine.note("已为同步集添加默认忽略规则：以 . 开头的隐藏文件/目录")
    }

    // ---- UiActions ----

    override fun enroll(serverUrl: String, token: String, deviceName: String, done: (String?) -> Unit) {
        lifecycleScope.launch {
            val error = withContext(Dispatchers.IO) {
                runCatching {
                    val key = app.engine.deviceKey()
                    val resp = ApiClient.enroll(this@MainActivity, serverUrl, token, key.publicKeySpkiBase64)
                    app.engine.settingsStore.update { cur ->
                        cur.copy(
                            serverUrl = ApiClient.normalizeBaseUrl(serverUrl),
                            deviceId = resp.device.id,
                            deviceName = deviceName.ifEmpty { resp.device.name },
                        )
                    }
                    app.engine.invalidateApi()
                    app.engine.note("设备登记成功：${resp.device.name}（${resp.device.id}）")
                }.exceptionOrNull()?.let {
                    val msg = it.message ?: it.javaClass.simpleName
                    app.engine.note("登记失败：$msg", "error")
                    app.engine.note("异常链：${describeException(it)}", "error")
                    msg
                }
            }
            if (error == null) startSyncService()
            done(error)
        }
    }

    /** 把异常链和最深层的堆栈帧拼成一行，供日志页直接查看。 */
    private fun describeException(e: Throwable): String {
        val chain = buildList {
            var c: Throwable? = e
            while (c != null && size < 6) { add("${c.javaClass.name}: ${c.message}"); c = c.cause }
        }.joinToString(" <- ")
        var deepest: Throwable = e
        while (deepest.cause != null) deepest = deepest.cause!!
        val frames = deepest.stackTrace.take(6).joinToString("; ") { it.toString() }
        return "$chain | frames: $frames"
    }

    override fun refreshSyncSets(done: (String?) -> Unit) {
        lifecycleScope.launch {
            val error = withContext(Dispatchers.IO) {
                runCatching { app.coordinator.refresh() }.exceptionOrNull()?.let {
                    app.engine.note("拉取同步集失败：${it.message}", "error")
                    app.engine.note("异常链：${describeException(it)}", "error")
                    it.message ?: "拉取失败"
                }
            }
            done(error)
        }
    }

    override fun chooseRoot(syncSetId: String) {
        pendingSyncSetId = syncSetId
        pickTree.launch(null)
    }

    override fun importCertificate() {
        pickCert.launch(arrayOf("*/*"))
    }

    override fun clearCertificate() {
        lifecycleScope.launch {
            withContext(Dispatchers.IO) {
                Tls.clearCa(this@MainActivity)
                app.engine.invalidateApi()
            }
            app.engine.note("已清除自定义证书")
        }
    }

    override fun syncNow() {
        startSyncService()
        lifecycleScope.launch {
            withContext(Dispatchers.IO) { runCatching { app.coordinator.syncAll() } }
        }
    }

    override fun startSyncService() {
        SyncService.start(this)
    }

    override fun stopSyncService() {
        SyncService.stop(this)
    }

    override fun setPaused(paused: Boolean) {
        app.engine.settingsStore.update { it.copy(paused = paused) }
        app.engine.note(if (paused) "已暂停同步" else "已恢复同步")
        if (paused) stopSyncService() else syncNow()
    }

    override fun setAutoStart(enabled: Boolean) {
        app.engine.settingsStore.update { it.copy(autoStart = enabled) }
    }

    override fun removeSyncSet(id: String) {
        app.engine.settingsStore.update { cur ->
            cur.copy(syncSets = cur.syncSets.filterNot { it.id == id })
        }
        app.engine.stateStore.delete(id)
        app.engine.note("已移除同步集 $id")
    }

    override fun setIgnorePatterns(syncSetId: String, patterns: List<String>) {
        app.engine.settingsStore.update { cur ->
            cur.copy(
                syncSets = cur.syncSets.map {
                    if (it.id == syncSetId) it.copy(ignore = patterns) else it
                },
            )
        }
        app.engine.note("已更新同步集 $syncSetId 的忽略规则（${patterns.size} 条）")
    }

    override fun resetDevice() {
        lifecycleScope.launch {
            withContext(Dispatchers.IO) {
                DeviceKey.reset(this@MainActivity)
                app.engine.settingsStore.update {
                    it.copy(serverUrl = "", deviceId = "", deviceName = "", syncSets = emptyList())
                }
                app.engine.invalidateApi()
                app.engine.stateStore.deleteAll()
            }
            stopSyncService()
            app.engine.note("已重置设备，请重新登记")
        }
    }
}
