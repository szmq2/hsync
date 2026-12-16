package dev.hsync.android.net

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener

/**
 * WebSocket 通知通道：只负责告知某个同步集有新变更，
 * 具体增量由 REST /changes 拉取。
 */
class WsClient(private val api: ApiClient) {

    interface Listener {
        fun onNotify(syncSetId: String, seq: Long)
        fun onOpen()
        fun onClosed(reason: String)
    }

    private var socket: WebSocket? = null

    fun connect(syncSetIds: List<String>, listener: Listener) {
        close()
        val request = api.wsRequest()
        val client = api.wsClient()
        socket = client.newWebSocket(request, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                val ids = syncSetIds.joinToString(",") { "\"$it\"" }
                webSocket.send("""{"type":"subscribe","sync_set_ids":[$ids]}""")
                listener.onOpen()
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                val obj = runCatching { Json.parseToJsonElement(text).jsonObject }.getOrNull() ?: return
                when (obj["type"]?.jsonPrimitive?.content) {
                    "notify" -> {
                        val id = obj["sync_set_id"]?.jsonPrimitive?.content ?: return
                        val seq = obj["seq"]?.jsonPrimitive?.content?.toLongOrNull() ?: 0
                        listener.onNotify(id, seq)
                    }
                    "ping" -> webSocket.send("""{"type":"pong"}""")
                    else -> Unit
                }
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                listener.onClosed(t.message ?: "WebSocket 断开")
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                listener.onClosed(reason)
            }
        })
    }

    fun close() {
        runCatching { socket?.close(1000, "client closing") }
        socket = null
    }
}
