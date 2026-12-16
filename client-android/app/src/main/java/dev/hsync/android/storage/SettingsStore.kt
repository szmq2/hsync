package dev.hsync.android.storage

import android.content.Context
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json

@Serializable
data class SyncSetConfig(
    /** 服务端同步集 ID */
    val id: String,
    /** SAF 目录 URI（字符串形式） */
    val localRootUri: String,
    val ignore: List<String> = emptyList(),
)

@Serializable
data class AppSettings(
    val serverUrl: String = "",
    val deviceId: String = "",
    val deviceName: String = "",
    val syncSets: List<SyncSetConfig> = emptyList(),
    /** 用户手动暂停同步 */
    val paused: Boolean = false,
    /** 启动时自动开始同步 */
    val autoStart: Boolean = true,
    /** 是否已把默认忽略规则合并进已有同步集（只做一次迁移） */
    val ignoreDefaultsApplied: Boolean = false,
) {
    val enrolled: Boolean get() = serverUrl.isNotEmpty() && deviceId.isNotEmpty()

    companion object {
        /**
         * 以 . 开头的文件/目录默认忽略：这类名称多为系统或应用私有数据
         * （如 .globalTrash、.thumbnails），不属于用户日常接触的文件。
         */
        val DEFAULT_IGNORE: List<String> = listOf("**/.*", "**/.*/**")
    }
}

/** 应用设置持久化（SharedPreferences + JSON）。 */
class SettingsStore(context: Context) {
    private val prefs = context.getSharedPreferences("hsync-settings", Context.MODE_PRIVATE)
    private val json = Json { ignoreUnknownKeys = true; encodeDefaults = true }

    private val _state = MutableStateFlow(read())
    val state: StateFlow<AppSettings> = _state.asStateFlow()

    private fun read(): AppSettings {
        val raw = prefs.getString(KEY, null) ?: return AppSettings()
        return runCatching { json.decodeFromString<AppSettings>(raw) }.getOrDefault(AppSettings())
    }

    fun load(): AppSettings = _state.value

    fun save(value: AppSettings) {
        prefs.edit().putString(KEY, json.encodeToString(value)).apply()
        _state.value = value
    }

    fun update(block: (AppSettings) -> AppSettings) {
        save(block(load()))
    }

    private companion object {
        const val KEY = "settings"
    }
}
