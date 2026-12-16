package dev.hsync.android.crypto

import java.security.SecureRandom

/**
 * hsync-v1 请求签名。签名内容为：
 * ```
 * hsync-v1
 * <METHOD>
 * <path?query>
 * <unix 秒>
 * <nonce 十六进制>
 * ```
 * 取 SHA-256 后用设备私钥 ECDSA 签名（DER，Base64）。
 * 实现上由 Signature("SHA256withECDSA") 对 payload 直接签名，
 * 等价于服务端 sha256(payload) + ECDSA 验签。
 */
object Signer {
    const val HEADER_DEVICE = "X-Hsync-Device"
    const val HEADER_TIMESTAMP = "X-Hsync-Timestamp"
    const val HEADER_NONCE = "X-Hsync-Nonce"
    const val HEADER_SIGNATURE = "X-Hsync-Signature"

    private const val SCHEME = "hsync-v1"
    private val random = SecureRandom()

    fun payload(method: String, requestUri: String, timestamp: String, nonce: String): ByteArray =
        "$SCHEME\n$method\n$requestUri\n$timestamp\n$nonce".toByteArray(Charsets.UTF_8)

    fun signHeaders(method: String, requestUri: String, deviceId: String, key: DeviceKey): Map<String, String> {
        require(deviceId.isNotEmpty()) { "device id is empty" }
        val timestamp = (System.currentTimeMillis() / 1000).toString()
        val nonceBytes = ByteArray(16).also { random.nextBytes(it) }
        val nonce = nonceBytes.toHex()
        // 服务端用 sha256(payload) 后直接 VerifyASN1。若此处先自算摘要再交给
        // SHA256withECDSA，会造成双重哈希导致校验失败，因此直接对 payload 签名。
        val signature = key.sign(payload(method, requestUri, timestamp, nonce))
        return mapOf(
            HEADER_DEVICE to deviceId,
            HEADER_TIMESTAMP to timestamp,
            HEADER_NONCE to nonce,
            HEADER_SIGNATURE to signature,
        )
    }

    private fun ByteArray.toHex(): String {
        val sb = StringBuilder(size * 2)
        for (b in this) sb.append("%02x".format(b))
        return sb.toString()
    }
}
