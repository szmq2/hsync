package dev.hsync.android.sync

import android.content.Context
import android.net.Uri
import dev.hsync.android.net.ApiException
import dev.hsync.android.net.SyncSet
import dev.hsync.android.storage.SyncSetConfig
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

/**
 * 组织一次完整同步：拉取服务端同步集 → 逐集同步。
 */
class SyncCoordinator(
    private val context: Context,
    private val engine: SyncEngine,
) {
    fun hasPermission(cfg: SyncSetConfig): Boolean {
        val uri = Uri.parse(cfg.localRootUri)
        return context.contentResolver.persistedUriPermissions.any { it.uri == uri && it.isReadPermission && it.isWritePermission }
    }

    private fun rootLabel(cfg: SyncSetConfig): String {
        val uri = Uri.parse(cfg.localRootUri)
        val id = runCatching {
            android.provider.DocumentsContract.getTreeDocumentId(uri)
        }.getOrElse { uri.lastPathSegment.orEmpty() }
        return id.substringAfter(':').ifEmpty { id }
    }

    private fun syncerFor(cfg: SyncSetConfig, rs: SyncSet): Syncer = Syncer(
        context = context,
        engine = engine,
        setId = rs.id,
        setName = rs.name,
        mode = rs.mode,
        rootUri = Uri.parse(cfg.localRootUri),
        ignore = cfg.ignore,
    )

    /** 拉取服务端同步集并刷新界面状态。 */
    suspend fun refresh(): List<SyncSet> = withContext(Dispatchers.IO) {
        val settings = engine.settings
        if (!settings.enrolled) return@withContext emptyList()
        val remote = engine.api().syncSets()
        val byId = remote.associateBy { it.id }
        val merged = LinkedHashMap<String, SetStatus>()
        val existing = engine.statuses.value
        for (cfg in settings.syncSets) {
            val rs = byId[cfg.id]
            val base = existing[cfg.id] ?: SetStatus(cfg.id)
            merged[cfg.id] = base.copy(
                name = rs?.name ?: cfg.id,
                mode = rs?.mode ?: "",
                rootLabel = rootLabel(cfg),
            )
        }
        engine.setAll(merged)
        remote
    }

    /** 同步全部已配置的同步集。 */
    suspend fun syncAll() = withContext(Dispatchers.IO) {
        val settings = engine.settings
        if (!settings.enrolled) return@withContext
        if (settings.paused) {
            engine.note("同步已暂停")
            return@withContext
        }
        val remote = try {
            refresh()
        } catch (e: Exception) {
            val msg = (e as? ApiException)?.message ?: e.message ?: "无法连接服务器"
            // 记录完整 cause 链，便于定位握手/解析类底层错误
            var c: Throwable? = e
            val chain = buildList {
                while (c != null) {
                    add("${c!!.javaClass.name}: ${c!!.message}")
                    c = c!!.cause
                    if (size > 8) break
                }
            }.joinToString(" <- ")
            engine.note("连接服务器失败：$msg", "error")
            engine.note("异常链：$chain", "error")
            var deepest: Throwable = e
            while (deepest.cause != null) deepest = deepest.cause!!
            engine.note("堆栈：${deepest.stackTrace.take(6).joinToString("; ")}", "error")
            settings.syncSets.forEach { cfg ->
                engine.setStatus(cfg.id) { it.copy(state = "error", message = msg) }
            }
            return@withContext
        }
        val byId = remote.associateBy { it.id }
        for (cfg in settings.syncSets) {
            if (engine.allPaused()) break
            val rs = byId[cfg.id]
            if (rs == null) {
                engine.setStatus(cfg.id) { it.copy(state = "error", message = "设备未被授权该同步集") }
                engine.note("同步集 ${cfg.id} 未授权", "warn")
                continue
            }
            if (!hasPermission(cfg)) {
                engine.setStatus(cfg.id) {
                    it.copy(state = "error", message = "目录访问权限已失效，请重新选择本地目录")
                }
                continue
            }
            engine.mutexFor(cfg.id).withLock {
                syncerFor(cfg, rs).syncOnce()
            }
        }
    }

    /** 同步单个同步集（WebSocket 通知触发）。 */
    suspend fun syncOne(syncSetId: String) = withContext(Dispatchers.IO) {
        val settings = engine.settings
        if (!settings.enrolled || settings.paused) return@withContext
        val cfg = settings.syncSets.firstOrNull { it.id == syncSetId } ?: return@withContext
        if (!hasPermission(cfg)) return@withContext
        val rs = runCatching { engine.api().syncSets().firstOrNull { it.id == syncSetId } }.getOrNull()
            ?: return@withContext
        engine.mutexFor(cfg.id).withLock {
            syncerFor(cfg, rs).syncOnce()
        }
    }

    suspend fun me() = withContext(Dispatchers.IO) { engine.api().me() }
}
