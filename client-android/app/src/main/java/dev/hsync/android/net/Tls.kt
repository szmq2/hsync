package dev.hsync.android.net

import android.content.Context
import android.net.Uri
import android.util.Base64
import java.io.File
import java.security.KeyStore
import java.security.cert.CertificateException
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocketFactory
import javax.net.ssl.TrustManagerFactory
import javax.net.ssl.X509TrustManager

/**
 * TLS 信任：系统 CA + 用户在设置页导入的自签名证书/CA。
 * 只影响本应用，不修改系统信任库。
 *
 * 用组合式 TrustManager：系统默认信任库原样保留（避免重新拷贝/解析系统证书），
 * 再额外追加用户导入的证书。
 */
object Tls {
    private const val CA_FILE = "server_ca.der"

    fun caFile(context: Context): File = File(context.filesDir, CA_FILE)

    fun hasCustomCa(context: Context): Boolean = caFile(context).let { it.exists() && it.length() > 0 }

    /** 导入 PEM 或 DER 证书；解析失败抛异常（会在 UI 层提示）。 */
    fun importCa(context: Context, uri: Uri) {
        val raw = context.contentResolver.openInputStream(uri)?.use { it.readBytes() }
            ?: throw IllegalArgumentException("无法读取所选文件")
        require(raw.isNotEmpty()) { "证书文件为空" }
        val der = toDer(raw)
        // 严格校验：必须能被 X.509 解析且是 X509Certificate
        val cert = CertificateFactory.getInstance("X.509")
            .generateCertificate(der.inputStream()) as? X509Certificate
            ?: throw IllegalArgumentException("该文件不是有效的 X.509 证书")
        // 提前触发公钥解析，避免在连接时才失败
        runCatching { cert.publicKey }
            .onFailure { throw IllegalArgumentException("证书公钥解析失败：${it.message}") }
        caFile(context).writeBytes(der)
    }

    fun clearCa(context: Context) {
        caFile(context).delete()
    }

    /** 把 PEM 或 DER 归一化为 DER 字节。 */
    private fun toDer(raw: ByteArray): ByteArray {
        // 去 UTF-8 BOM
        val bom = if (raw.size >= 3 && raw[0] == 0xEF.toByte() && raw[1] == 0xBB.toByte() && raw[2] == 0xBF.toByte()) 3 else 0
        if (raw.size > bom && raw[bom] == '-'.code.toByte()) {
            val text = String(raw, Charsets.US_ASCII)
            val start = text.indexOf("-----BEGIN CERTIFICATE-----")
            require(start >= 0) { "PEM 文件中未找到证书块" }
            val end = text.indexOf("-----END CERTIFICATE-----", start)
            require(end > start) { "PEM 文件不完整" }
            val body = text.substring(start + "-----BEGIN CERTIFICATE-----".length, end)
                .filterNot { it.isWhitespace() }
            return Base64.decode(body, Base64.DEFAULT)
        }
        return raw
    }

    private fun customCert(context: Context): X509Certificate? {
        if (!hasCustomCa(context)) return null
        return runCatching {
            CertificateFactory.getInstance("X.509")
                .generateCertificate(caFile(context).inputStream()) as X509Certificate
        }.getOrNull()
    }

    /** 系统默认信任库（不重新解析系统 CA）。 */
    private fun systemTrustManager(): X509TrustManager? {
        val tmf = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm())
        tmf.init(null as KeyStore?)
        return tmf.trustManagers.filterIsInstance<X509TrustManager>().firstOrNull()
    }

    /** 只包含用户导入证书的信任库。 */
    private fun customTrustManager(context: Context): X509TrustManager? {
        val cert = customCert(context) ?: return null
        val ks = KeyStore.getInstance(KeyStore.getDefaultType()).apply { load(null, null) }
        ks.setCertificateEntry("hsync-custom", cert)
        val tmf = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm())
        tmf.init(ks)
        return tmf.trustManagers.filterIsInstance<X509TrustManager>().firstOrNull()
    }

    fun trustManager(context: Context): X509TrustManager {
        val tms = listOfNotNull(systemTrustManager(), customTrustManager(context))
        require(tms.isNotEmpty()) { "没有可用的 TrustManager" }
        val base = if (tms.size == 1) tms.first() else CompositeTrustManager(tms)
        // 外层包装：握手失败时把证书链详情（公钥算法/签名算法）附加到异常消息，
        // 方便在 App 日志页直接定位是哪张证书导致 Conscrypt 解析失败。
        return DiagnosticTrustManager(base)
    }

    fun socketFactory(context: Context): Pair<SSLSocketFactory, X509TrustManager> {
        val tm = trustManager(context)
        val ctx = SSLContext.getInstance("TLS")
        ctx.init(null, arrayOf(tm), null)
        return ctx.socketFactory to tm
    }
}

/**
 * 多个 TrustManager 组合：任一信任即通过。
 * 避免重新拷贝系统 CA 导致的重复解析问题。
 */
private class CompositeTrustManager(private val delegates: List<X509TrustManager>) : X509TrustManager {
    override fun checkClientTrusted(chain: Array<out X509Certificate>?, authType: String?) {
        var last: Exception? = null
        for (tm in delegates) {
            try {
                tm.checkClientTrusted(chain, authType)
                return
            } catch (e: Exception) {
                last = e
            }
        }
        throw last ?: CertificateException("客户端证书不被信任")
    }

    override fun checkServerTrusted(chain: Array<out X509Certificate>?, authType: String?) {
        var last: Exception? = null
        for (tm in delegates) {
            try {
                tm.checkServerTrusted(chain, authType)
                return
            } catch (e: Exception) {
                last = e
            }
        }
        throw last ?: CertificateException("服务端证书不被信任")
    }

    override fun getAcceptedIssuers(): Array<X509Certificate> =
        delegates.flatMap { it.acceptedIssuers.toList() }.toTypedArray()
}

/**
 * 诊断包装：证书校验失败时，把链中每张证书的 subject / 公钥算法 / 签名算法
 * 拼到异常消息里，便于在无 adb 的情况下定位根因。
 */
private class DiagnosticTrustManager(private val delegate: X509TrustManager) : X509TrustManager {
    override fun checkClientTrusted(chain: Array<out X509Certificate>?, authType: String?) {
        delegate.checkClientTrusted(chain, authType)
    }

    override fun checkServerTrusted(chain: Array<out X509Certificate>?, authType: String?) {
        try {
            delegate.checkServerTrusted(chain, authType)
        } catch (e: CertificateException) {
            val detail = describeChain(chain)
            throw CertificateException("${e.message}; chain=$detail", e)
        }
    }

    override fun getAcceptedIssuers(): Array<X509Certificate> = delegate.acceptedIssuers

    private fun describeChain(chain: Array<out X509Certificate>?): String {
        if (chain == null || chain.isEmpty()) return "(无证书链)"
        return chain.joinToString(" | ") { c ->
            runCatching {
                val subj = c.subjectX500Principal.name.substringAfter("CN=").substringBefore(",")
                "$subj[pubkey=${c.publicKey.algorithm},sig=${c.sigAlgName}]"
            }.getOrDefault("<?>")
        }
    }
}
