package dev.hsync.android.net

import android.content.Context
import dev.hsync.android.crypto.DeviceKey
import dev.hsync.android.crypto.Signer
import kotlinx.serialization.json.Json
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import java.io.IOException
import java.io.OutputStream
import java.util.concurrent.TimeUnit

data class Credentials(val deviceId: String, val key: DeviceKey)

data class DownloadResult(
    val status: Int,
    val contentHash: String,
    val fileVersion: Long,
    val etag: String,
    val written: Long,
)

/**
 * hsync Server v1 REST 客户端。所有请求使用设备私钥签名。
 */
class ApiClient(
    baseUrl: String,
    private val credentials: () -> Credentials?,
    context: Context,
) {
    val baseUrl: String = normalizeBaseUrl(baseUrl)

    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = true
        explicitNulls = false
    }

    private val tls: Pair<javax.net.ssl.SSLSocketFactory, javax.net.ssl.X509TrustManager> =
        Tls.socketFactory(context)

    private val http: OkHttpClient = OkHttpClient.Builder()
        .sslSocketFactory(tls.first, tls.second)
        // 在 network interceptor 中签名：OkHttp 在连接复用失败时会自动重试，
        // 若在构造请求时签名，重试会重复使用同一 nonce，被服务端判为 replay。
        .addNetworkInterceptor { chain ->
            val req = chain.request()
            val creds = credentials()
            if (creds == null) {
                chain.proceed(req)
            } else {
                val query = req.url.encodedQuery
                val uri = req.url.encodedPath + if (query.isNullOrEmpty()) "" else "?$query"
                val signed = req.newBuilder()
                Signer.signHeaders(req.method, uri, creds.deviceId, creds.key)
                    .forEach { (k, v) -> signed.header(k, v) }
                chain.proceed(signed.build())
            }
        }
        .connectTimeout(20, TimeUnit.SECONDS)
        .readTimeout(60, TimeUnit.SECONDS)
        .writeTimeout(60, TimeUnit.SECONDS)
        .build()

    /** 分块上传/下载用更长的超时，避免慢链路中断。 */
    private val transferHttp: OkHttpClient = http.newBuilder()
        .readTimeout(10, TimeUnit.MINUTES)
        .writeTimeout(10, TimeUnit.MINUTES)
        .build()

    private val jsonMedia = "application/json; charset=utf-8".toMediaType()
    private val binMedia = "application/octet-stream".toMediaType()

    // ---- 基础请求 ----

    private fun newRequest(method: String, pathAndQuery: String, body: RequestBody?, extraHeaders: Map<String, String> = emptyMap()): Request {
        val url = (baseUrl + pathAndQuery).toHttpUrl()
        val builder = Request.Builder().url(url)
        when (method) {
            "GET" -> builder.get()
            "POST" -> builder.post(body ?: ByteArray(0).toRequestBody(jsonMedia))
            "PUT" -> builder.put(body ?: ByteArray(0).toRequestBody(binMedia))
            "DELETE" -> builder.delete()
            else -> throw IllegalArgumentException("unsupported method $method")
        }
        requireNotNull(credentials()) { "设备尚未登记" }
        extraHeaders.forEach { (k, v) -> builder.header(k, v) }
        return builder.build()
    }

    private fun execute(request: Request, client: OkHttpClient = http): String {
        try {
            client.newCall(request).execute().use { resp -> return readBody(resp) }
        } catch (e: IOException) {
            throw TransportException(e.message ?: "网络错误", e)
        }
    }

    private fun readBody(resp: Response): String {
        val text = resp.body?.string().orEmpty()
        if (!resp.isSuccessful) throw ApiException.fromResponse(resp.code, text)
        return text
    }

    private inline fun <reified T> decode(text: String): T = json.decodeFromString(text)

    private fun jsonBody(value: String): RequestBody = value.toRequestBody(jsonMedia)

    // ---- 接口 ----

    fun me(): MeResponse =
        decode(execute(newRequest("GET", "/api/v1/me", null)))

    fun syncSets(): List<SyncSet> =
        decode<SyncSetsEnvelope>(execute(newRequest("GET", "/api/v1/sync-sets", null))).items

    fun manifest(syncSetId: String, cursor: String?, limit: Int = 500, includeDeleted: Boolean = false): ManifestResponse {
        val q = buildString {
            append("/api/v1/sync-sets/").append(encode(syncSetId)).append("/manifest?limit=").append(limit)
            if (!cursor.isNullOrEmpty()) append("&cursor=").append(encode(cursor))
            if (includeDeleted) append("&include_deleted=true")
        }
        return decode(execute(newRequest("GET", q, null)))
    }

    fun changes(syncSetId: String, sinceSeq: Long, limit: Int = 500): ChangesResponse {
        val q = "/api/v1/sync-sets/${encode(syncSetId)}/changes?since_seq=$sinceSeq&limit=$limit"
        return decode(execute(newRequest("GET", q, null)))
    }

    fun reportCursor(syncSetId: String, seq: Long) {
        execute(newRequest("POST", "/api/v1/sync-sets/${encode(syncSetId)}/cursor", jsonBody("""{"last_seq":$seq}""")))
    }

    fun createUpload(syncSetId: String, req: UploadCreateRequest): UploadSession =
        decode(execute(newRequest("POST", "/api/v1/sync-sets/${encode(syncSetId)}/uploads", jsonBody(json.encodeToString(UploadCreateRequest.serializer(), req)))))

    fun getUpload(uploadId: String): UploadSession =
        decode(execute(newRequest("GET", "/api/v1/uploads/${encode(uploadId)}", null)))

    fun putPart(uploadId: String, index: Int, data: ByteArray, sha256Hex: String) {
        val req = newRequest(
            "PUT",
            "/api/v1/uploads/${encode(uploadId)}/parts/$index",
            data.toRequestBody(binMedia),
            mapOf("X-Chunk-SHA256" to sha256Hex),
        )
        execute(req, transferHttp)
    }

    fun completeUpload(uploadId: String, contentHash: String): FileEntry? {
        val text = execute(
            newRequest("POST", "/api/v1/uploads/${encode(uploadId)}/complete", jsonBody("""{"content_hash":"$contentHash"}""")),
        )
        return decode<FileEnvelope>(text).file
    }

    fun cancelUpload(uploadId: String) {
        execute(newRequest("DELETE", "/api/v1/uploads/${encode(uploadId)}", null))
    }

    fun download(
        syncSetId: String,
        fileId: Long,
        version: Long,
        offset: Long,
        etag: String,
        out: OutputStream,
        onProgress: ((Long) -> Unit)? = null,
    ): DownloadResult {
        val path = "/api/v1/sync-sets/${encode(syncSetId)}/files/$fileId/versions/$version"
        val builder = Request.Builder().url((baseUrl + path).toHttpUrl()).get()
        val creds = credentials() ?: throw TransportException("设备尚未登记")
        val url = (baseUrl + path).toHttpUrl()
        Signer.signHeaders("GET", url.encodedPath, creds.deviceId, creds.key)
            .forEach { (k, v) -> builder.header(k, v) }
        if (offset > 0) {
            builder.header("Range", "bytes=$offset-")
            if (etag.isNotEmpty()) builder.header("If-Range", etag)
        }
        try {
            transferHttp.newCall(builder.build()).execute().use { resp ->
                if (resp.code != 200 && resp.code != 206) {
                    throw ApiException.fromResponse(resp.code, resp.body?.string().orEmpty())
                }
                val body = resp.body ?: throw TransportException("响应体为空")
                val buf = ByteArray(64 * 1024)
                var written = 0L
                body.byteStream().use { input ->
                    while (true) {
                        val n = input.read(buf)
                        if (n < 0) break
                        out.write(buf, 0, n)
                        written += n
                        onProgress?.invoke(written)
                    }
                }
                out.flush()
                return DownloadResult(
                    status = resp.code,
                    contentHash = resp.header("X-Content-SHA256").orEmpty(),
                    fileVersion = resp.header("X-File-Version")?.toLongOrNull() ?: 0,
                    etag = resp.header("ETag").orEmpty(),
                    written = written,
                )
            }
        } catch (e: IOException) {
            throw TransportException(e.message ?: "网络错误", e)
        }
    }

    fun mkdir(syncSetId: String, path: String, baseVersion: Long): FileEntry? {
        val body = jsonBody(json.encodeToString(MkdirRequest.serializer(), MkdirRequest(path, baseVersion)))
        return decode<FileEnvelope>(execute(newRequest("POST", "/api/v1/sync-sets/${encode(syncSetId)}/entries/mkdir", body))).file
    }

    fun deleteEntries(syncSetId: String, req: DeleteRequest): DeleteResponse {
        val body = jsonBody(json.encodeToString(DeleteRequest.serializer(), req))
        return decode(execute(newRequest("POST", "/api/v1/sync-sets/${encode(syncSetId)}/entries/delete", body)))
    }

    // ---- 回收站 ----

    fun trashList(syncSetId: String?, cursor: String?, limit: Int = 100): TrashListResponse {
        val q = buildString {
            append("/api/v1/trash?limit=").append(limit)
            if (!syncSetId.isNullOrEmpty()) append("&sync_set_id=").append(encode(syncSetId))
            if (!cursor.isNullOrEmpty()) append("&cursor=").append(cursor)
        }
        return decode(execute(newRequest("GET", q, null)))
    }

    fun restoreTrash(trashId: String, path: String = ""): FileEntry? {
        val body = jsonBody("""{"path":"${path.replace("\"", "\\\"")}"}""")
        return decode<FileEnvelope>(execute(newRequest("POST", "/api/v1/trash/${encode(trashId)}/restore", body))).file
    }

    fun purgeTrash(trashId: String) {
        execute(newRequest("DELETE", "/api/v1/trash/${encode(trashId)}", null))
    }

    fun wsRequest(): Request {
        // OkHttp 的 HttpUrl 只接受 http/https scheme；newWebSocket 会自动将 https 升级为 wss，
        // 这里不能传 wss://，否则 HttpUrl 解析抛 IllegalArgumentException 导致协程崩溃。
        val url = (baseUrl.trimEnd('/') + "/api/v1/ws").toHttpUrl()
        val builder = Request.Builder().url(url).get()
        val creds = credentials() ?: throw TransportException("设备尚未登记")
        Signer.signHeaders("GET", url.encodedPath, creds.deviceId, creds.key)
            .forEach { (k, v) -> builder.header(k, v) }
        return builder.build()
    }

    fun wsClient(): OkHttpClient = http.newBuilder()
        .readTimeout(0, TimeUnit.MILLISECONDS)
        .pingInterval(30, TimeUnit.SECONDS)
        .build()

    private fun encode(s: String): String =
        java.net.URLEncoder.encode(s, "UTF-8").replace("+", "%20")

    @kotlinx.serialization.Serializable
    internal data class SyncSetsEnvelope(val items: List<SyncSet> = emptyList())

    @kotlinx.serialization.Serializable
    internal data class MkdirRequest(val path: String, @kotlinx.serialization.SerialName("base_version") val baseVersion: Long)

    companion object {
        /** 校验并规范化 Server URL；非 loopback 拒绝明文 http。 */
        fun normalizeBaseUrl(raw: String): String {
            var trimmed = raw.trim()
            require(trimmed.isNotEmpty()) { "server_url 为空" }
            if (!trimmed.startsWith("http://") && !trimmed.startsWith("https://")) {
                trimmed = "https://$trimmed"
            }
            val url = trimmed.toHttpUrl()
            val scheme = url.scheme.lowercase()
            require(scheme == "http" || scheme == "https") { "unsupported scheme $scheme" }
            if (scheme == "http") {
                val host = url.host
                val loopback = host == "localhost" || host == "127.0.0.1" || host == "::1"
                require(loopback) { "非本机地址必须使用 https://" }
            }
            return url.toString().trimEnd('/')
        }

        /** 一次性登记：使用注册令牌，不上送私钥。 */
        fun enroll(context: Context, baseUrl: String, token: String, publicKeyB64: String): EnrollResponse {
            val normalized = normalizeBaseUrl(baseUrl)
            val (factory, tm) = Tls.socketFactory(context)
            val client = OkHttpClient.Builder()
                .sslSocketFactory(factory, tm)
                .connectTimeout(20, TimeUnit.SECONDS)
                .readTimeout(30, TimeUnit.SECONDS)
                .build()
            val body = """{"public_key":"$publicKeyB64"}"""
                .toRequestBody("application/json; charset=utf-8".toMediaType())
            val req = Request.Builder()
                .url(normalized + "/api/v1/devices/enroll")
                .header("Authorization", "Bearer " + token.trim().removePrefix("Bearer ").trim())
                .post(body)
                .build()
            try {
                client.newCall(req).execute().use { resp ->
                    val text = resp.body?.string().orEmpty()
                    if (!resp.isSuccessful) throw ApiException.fromResponse(resp.code, text)
                    return Json { ignoreUnknownKeys = true }.decodeFromString(text)
                }
            } catch (e: IOException) {
                throw TransportException(e.message ?: "网络错误", e)
            }
        }
    }
}
