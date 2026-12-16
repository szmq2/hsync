package dev.hsync.android.net

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject

/** 服务端统一错误信封。 */
class ApiException(
    val status: Int,
    val code: String,
    override val message: String,
    val details: JsonObject? = null,
) : Exception("$code (http $status): $message") {

    /** details.current 中的远端当前条目。 */
    val current: FileEntry?
        get() {
            val d = details ?: return null
            val cur = d["current"] ?: return null
            return runCatching { Json.decodeFromString(FileEntry.serializer(), cur.toString()) }.getOrNull()
        }

    val affectedFiles: Int
        get() = details?.get("affected_files")?.toString()?.toIntOrNull() ?: 0

    val threshold: Int
        get() = details?.get("threshold")?.toString()?.toIntOrNull() ?: 0

    val samplePaths: List<String>
        get() = details?.get("sample_paths")?.toString()
            ?.let { runCatching { Json.decodeFromString<List<String>>(it) }.getOrNull() }
            ?: emptyList()

    companion object {
        fun fromResponse(status: Int, body: String): ApiException {
            val parsed = runCatching { Json.parseToJsonElement(body).jsonObject }.getOrNull()
            val err = parsed?.get("error")?.let { runCatching { it.jsonObject }.getOrNull() }
            if (err != null) {
                val code = err["code"]?.toString()?.trim('"') ?: "http_$status"
                val msg = err["message"]?.toString()?.trim('"').orEmpty()
                val details = err["details"]?.let { runCatching { it.jsonObject }.getOrNull() }
                return ApiException(status, code, msg, details)
            }
            return ApiException(status, "http_$status", body.take(300))
        }
    }
}

fun Throwable.isApiCode(code: String): Boolean = this is ApiException && this.code == code

/** 网络不可用、超时等可重试错误。 */
class TransportException(message: String, cause: Throwable? = null) : Exception(message, cause)
