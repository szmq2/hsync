package dev.hsync.android.net

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

@Serializable
data class Device(
    val id: String,
    val name: String,
    @SerialName("created_at") val createdAt: Long = 0,
)

@Serializable
data class Limits(
    @SerialName("default_chunk_size") val defaultChunkSize: Long = 4L shl 20,
    @SerialName("max_chunk_size") val maxChunkSize: Long = 8L shl 20,
    @SerialName("max_path_bytes") val maxPathBytes: Int = 1024,
    @SerialName("max_batch_items") val maxBatchItems: Int = 1000,
)

@Serializable
data class MeResponse(
    val device: Device,
    @SerialName("server_version") val serverVersion: String = "",
    val limits: Limits = Limits(),
)

@Serializable
data class SyncSet(
    val id: String,
    val name: String,
    @SerialName("root_path") val rootPath: String = "",
    val mode: String,
    @SerialName("delete_confirm_threshold") val deleteConfirmThreshold: Int = 0,
    @SerialName("created_at") val createdAt: Long = 0,
    @SerialName("updated_at") val updatedAt: Long = 0,
)

@Serializable
data class FileEntry(
    @SerialName("file_id") val fileId: Long,
    @SerialName("sync_set_id") val syncSetId: String = "",
    val path: String,
    val kind: String,
    val size: Long = 0,
    @SerialName("content_hash") val contentHash: String? = null,
    val version: Long = 1,
    val mtime: Long = 0,
    val deleted: Boolean = false,
) {
    val hash: String get() = contentHash.orEmpty()
    val isDir: Boolean get() = kind == "dir"
}

@Serializable
data class ManifestResponse(
    val items: List<FileEntry> = emptyList(),
    @SerialName("next_cursor") val nextCursor: String? = null,
    @SerialName("snapshot_seq") val snapshotSeq: Long = 0,
)

@Serializable
data class Change(
    val seq: Long,
    @SerialName("file_id") val fileId: Long,
    val op: String,
    val path: String,
    val kind: String,
    val size: Long = 0,
    @SerialName("content_hash") val contentHash: String? = null,
    val version: Long = 1,
    val mtime: Long = 0,
    @SerialName("device_id") val deviceId: String? = null,
    @SerialName("created_at") val createdAt: Long = 0,
) {
    val hash: String get() = contentHash.orEmpty()
}

@Serializable
data class ChangesResponse(
    val items: List<Change> = emptyList(),
    @SerialName("next_seq") val nextSeq: Long = 0,
    @SerialName("has_more") val hasMore: Boolean = false,
)

@Serializable
data class UploadCreateRequest(
    @SerialName("upload_id") val uploadId: String,
    val path: String,
    @SerialName("base_version") val baseVersion: Long,
    val size: Long,
    val mtime: Long,
    @SerialName("chunk_size") val chunkSize: Long,
    @SerialName("content_hash") val contentHash: String,
)

@Serializable
data class UploadSession(
    @SerialName("upload_id") val uploadId: String,
    val path: String = "",
    val status: String = "open",
    @SerialName("chunk_size") val chunkSize: Long = 0,
    val size: Long = 0,
    @SerialName("received_parts") val receivedParts: List<Int> = emptyList(),
    @SerialName("expires_at") val expiresAt: Long = 0,
    val file: FileEntry? = null,
)

@Serializable
data class DeleteItem(
    @SerialName("file_id") val fileId: Long,
    @SerialName("base_version") val baseVersion: Long,
)

@Serializable
data class DeleteRequest(
    val items: List<DeleteItem>,
    val recursive: Boolean = false,
    val confirm: Boolean = false,
)

@Serializable
data class DeleteError(
    @SerialName("file_id") val fileId: Long = 0,
    val code: String = "",
    val message: String = "",
    val current: FileEntry? = null,
)

@Serializable
data class DeleteResponse(
    @SerialName("deleted_files") val deletedFiles: Int = 0,
    @SerialName("deleted_dirs") val deletedDirs: Int = 0,
    @SerialName("last_seq") val lastSeq: Long = 0,
    val errors: List<DeleteError> = emptyList(),
)

@Serializable
data class EnrollResponse(
    val device: Device,
    val enrolled: Boolean = false,
    @SerialName("server_time") val serverTime: Long = 0,
)

@Serializable
internal data class EnrollRequest(val public_key: String)

@Serializable
internal data class FileEnvelope(val file: FileEntry? = null)

@Serializable
data class TrashListResponse(
    val items: List<TrashEntry> = emptyList(),
    @SerialName("next_cursor") val nextCursor: String? = null,
)

@Serializable
data class TrashEntry(
    val id: String,
    @SerialName("sync_set_id") val syncSetId: String = "",
    @SerialName("original_path") val originalPath: String = "",
    val version: Long = 0,
    val size: Long = 0,
    @SerialName("content_hash") val contentHash: String? = null,
    val reason: String = "",
    @SerialName("device_id") val deviceId: String? = null,
    @SerialName("created_at") val createdAt: Long = 0,
    @SerialName("expires_at") val expiresAt: Long = 0,
    @SerialName("restored_at") val restoredAt: Long? = null,
)
