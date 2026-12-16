package dev.hsync.android.crypto

import android.content.Context
import android.util.Base64
import java.io.File
import java.security.KeyFactory
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.Signature
import java.security.spec.ECGenParameterSpec
import java.security.spec.PKCS8EncodedKeySpec

/**
 * 设备 ECDSA P-256 密钥。私钥以 PKCS#8 PEM 保存在应用私有目录，
 * 首次登记时上传 SPKI 公钥，之后所有请求用它签名。
 */
class DeviceKey private constructor(val keyPair: KeyPair) {

    val publicKeySpkiBase64: String
        get() = Base64.encodeToString(keyPair.public.encoded, Base64.NO_WRAP)

    /** SHA256withECDSA，输出 DER 经 Base64 编码后的签名。 */
    fun sign(data: ByteArray): String {
        val sig = Signature.getInstance("SHA256withECDSA")
        sig.initSign(keyPair.private)
        sig.update(data)
        return Base64.encodeToString(sig.sign(), Base64.NO_WRAP)
    }

    companion object {
        private const val FILE_NAME = "device.key"

        fun file(context: Context): File = File(context.filesDir, FILE_NAME)

        fun publicFile(context: Context): File = File(context.filesDir, "$FILE_NAME.pub")

        fun exists(context: Context): Boolean = file(context).length() > 0

        /** 读取已有私钥，不存在或损坏则生成并落盘。 */
        fun loadOrCreate(context: Context): DeviceKey {
            val priv = file(context)
            val pub = publicFile(context)
            if (priv.length() > 0 && pub.length() > 0) {
                // 私钥与公钥需分别从各自文件读取；解析失败说明文件损坏，退回重新生成
                val existing = runCatching {
                    DeviceKey(KeyPair(readPublic(pub), readPrivate(priv)))
                }.getOrNull()
                if (existing != null) return existing
            }
            return generate(context)
        }

        /** 重新生成密钥（换机或重新登记时使用）。 */
        fun reset(context: Context): DeviceKey {
            file(context).delete()
            publicFile(context).delete()
            return generate(context)
        }

        private fun generate(context: Context): DeviceKey {
            val gen = KeyPairGenerator.getInstance("EC")
            gen.initialize(ECGenParameterSpec("secp256r1"))
            val kp = gen.generateKeyPair()
            val priv = file(context)
            priv.writeBytes(pem(kp.private.encoded).toByteArray(Charsets.US_ASCII))
            publicFile(context)
                .writeBytes(Base64.encodeToString(kp.public.encoded, Base64.NO_WRAP).toByteArray(Charsets.US_ASCII))
            priv.setReadable(false, false)
            priv.setReadable(true, true)
            return DeviceKey(kp)
        }

        private fun readPrivate(f: File): java.security.PrivateKey {
            val body = f.readText(Charsets.US_ASCII)
                .replace("-----BEGIN PRIVATE KEY-----", "")
                .replace("-----END PRIVATE KEY-----", "")
                .filterNot { it.isWhitespace() }
            val der = Base64.decode(body, Base64.DEFAULT)
            return KeyFactory.getInstance("EC").generatePrivate(PKCS8EncodedKeySpec(der))
        }

        private fun readPublic(f: File): java.security.PublicKey {
            val der = Base64.decode(f.readText(Charsets.US_ASCII), Base64.DEFAULT)
            return KeyFactory.getInstance("EC")
                .generatePublic(java.security.spec.X509EncodedKeySpec(der))
        }

        private fun pem(der: ByteArray): String {
            val b64 = Base64.encodeToString(der, Base64.NO_WRAP)
            val chunks = b64.chunked(64).joinToString("\n")
            return "-----BEGIN PRIVATE KEY-----\n$chunks\n-----END PRIVATE KEY-----\n"
        }
    }
}
