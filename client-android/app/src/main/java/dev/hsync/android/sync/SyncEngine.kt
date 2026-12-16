package dev.hsync.android.sync

import android.content.Context
import dev.hsync.android.crypto.DeviceKey
import dev.hsync.android.net.ApiClient
import dev.hsync.android.net.Credentials
import dev.hsync.android.net.Tls
import dev.hsync.android.storage.AppSettings
import dev.hsync.android.storage.SettingsStore
import dev.hsync.android.storage.StateStore
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.sync.Mutex
import java.io.File
import java.util.concurrent.ConcurrentHashMap

/** 正在传输的单个文件。 */
data class ActiveTransfer(
    val path: String,
    val done: Long = 0,
    val total: Long = 0,
    /** 该文件的平均速率（字节/秒） */
    val bps: Long = 0,
)

/** 单个同步集的运行状态。 */
data class SetStatus(
    val id: String,
    val name: String = "",
    val mode: String = "",
    /** idle | syncing | error | paused */
    val state: String = "idle",
    val message: String = "",
    val lastSyncAt: Long = 0,
    val uploadBytes: Long = 0,
    /** 实时上传速率（字节/秒） */
    val uploadBps: Long = 0,
    val downloadBytes: Long = 0,
    val pendingUploads: Int = 0,
    /** 本次运行累计产生的冲突副本数 */
    val conflicts: Int = 0,
    val current: String = "",
    /** 并发上传中的文件列表（含单文件进度与速率） */
    val active: List<ActiveTransfer> = emptyList(),
    val rootLabel: String = "",
)

data class ActivityLine(val time: Long, val level: String, val message: String)

/**
 * 同步引擎：持有 API 客户端、持久化状态与各同步集的运行状态。
 */
class SyncEngine(
    private val context: Context,
    val settingsStore: SettingsStore,
) {
    val stateStore = StateStore(File(context.filesDir, "state"))
    val cacheDir: File = File(context.cacheDir, "hsync").apply { mkdirs() }

    private val _statuses = MutableStateFlow<Map<String, SetStatus>>(emptyMap())
    val statuses: StateFlow<Map<String, SetStatus>> = _statuses.asStateFlow()

    private val _activity = MutableStateFlow<List<ActivityLine>>(emptyList())
    val activity: StateFlow<List<ActivityLine>> = _activity.asStateFlow()

    val settings: AppSettings get() = settingsStore.load()

    private val mutexes = ConcurrentHashMap<String, Mutex>()

    @Volatile
    private var cachedApi: ApiClient? = null

    @Volatile
    private var cachedKey: Pair<String, Long>? = null

    fun deviceKey(): DeviceKey = DeviceKey.loadOrCreate(context)

    /** 按当前设置构造 API 客户端；服务器地址或证书变化时重建。 */
    fun api(): ApiClient {
        val s = settings
        val caStamp = Tls.caFile(context).let { if (it.exists()) it.lastModified() else 0L }
        val stamp = s.serverUrl to caStamp
        cachedApi?.let { if (cachedKey == stamp) return it }
        val key = deviceKey()
        val client = ApiClient(s.serverUrl, {
            val cur = settings
            if (cur.deviceId.isEmpty()) null else Credentials(cur.deviceId, key)
        }, context)
        cachedApi = client
        cachedKey = stamp
        return client
    }

    fun invalidateApi() {
        cachedApi = null
        cachedKey = null
    }

    fun mutexFor(syncSetId: String): Mutex = mutexes.getOrPut(syncSetId) { Mutex() }

    private val statusLock = Any()

    fun setStatus(id: String, transform: (SetStatus) -> SetStatus) {
        // 并行上传时多个 worker 会并发更新，需串行化读改写
        synchronized(statusLock) {
            val current = _statuses.value
            val base = current[id] ?: SetStatus(id)
            _statuses.value = current + (id to transform(base))
        }
    }

    fun setAll(statuses: Map<String, SetStatus>) {
        _statuses.value = statuses
    }

    fun allPaused(): Boolean = settings.paused

    fun note(message: String, level: String = "info") {
        val line = ActivityLine(System.currentTimeMillis(), level, message)
        val list = (_activity.value + line).takeLast(300)
        _activity.value = list
        // 同步到 logcat，便于 adb 抓取（tag=hsync）
        when (level) {
            "error" -> android.util.Log.e("hsync", message)
            "warn" -> android.util.Log.w("hsync", message)
            else -> android.util.Log.i("hsync", message)
        }
    }

    fun clearActivity() {
        _activity.value = emptyList()
    }
}
