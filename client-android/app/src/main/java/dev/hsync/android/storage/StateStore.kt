package dev.hsync.android.storage

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import java.io.File

/** 一条已知路径的同步状态，字段与 client-pc/internal/state 一致。 */
@Serializable
data class Entry(
    @SerialName("file_id") val fileId: Long = 0,
    val kind: String = "file",
    val version: Long = 0,
    val size: Long = 0,
    val mtime: Long = 0,
    @SerialName("content_hash") val contentHash: String = "",
    val deleted: Boolean = false,
    @SerialName("local_size") val localSize: Long = 0,
    @SerialName("local_mtime") val localMtime: Long = 0,
    @SerialName("local_hash") val localHash: String = "",
    val present: Boolean = false,
) {
    val isDir: Boolean get() = kind == "dir"
}

/** 可续传的上传会话。 */
@Serializable
data class UploadProgress(
    @SerialName("upload_id") val uploadId: String = "",
    val path: String = "",
    @SerialName("base_version") val baseVersion: Long = 0,
    val size: Long = 0,
    val mtime: Long = 0,
    val hash: String = "",
    @SerialName("chunk_size") val chunkSize: Long = 0,
    val received: List<Int> = emptyList(),
)

@Serializable
data class SyncState(
    @SerialName("sync_set_id") var syncSetId: String = "",
    var initialized: Boolean = false,
    var cursor: Long = 0,
    val entries: MutableMap<String, Entry> = mutableMapOf(),
    val uploads: MutableMap<String, UploadProgress> = mutableMapOf(),
)

/** 每个同步集一个 JSON 状态文件，原子写入。 */
class StateStore(private val dir: File) {
    private val json = Json { ignoreUnknownKeys = true; encodeDefaults = true; prettyPrint = false }
    private val lock = Any()

    init {
        if (!dir.exists()) dir.mkdirs()
    }

    fun load(syncSetId: String): SyncState {
        val f = File(dir, "$syncSetId.json")
        if (!f.exists()) return SyncState(syncSetId = syncSetId)
        return runCatching {
            json.decodeFromString<SyncState>(f.readText()).also { it.syncSetId = syncSetId }
        }.getOrElse { SyncState(syncSetId = syncSetId) }
    }

    fun save(state: SyncState) {
        synchronized(lock) {
            val f = File(dir, "${state.syncSetId}.json")
            val tmp = File(dir, "${state.syncSetId}.json.tmp")
            tmp.writeText(json.encodeToString(state))
            if (!tmp.renameTo(f)) {
                f.delete()
                tmp.renameTo(f)
            }
        }
    }

    fun delete(syncSetId: String) {
        File(dir, "$syncSetId.json").delete()
    }

    fun deleteAll() {
        dir.listFiles()?.forEach { it.delete() }
    }
}
