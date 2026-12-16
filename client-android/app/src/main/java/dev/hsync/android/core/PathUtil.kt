package dev.hsync.android.core

/**
 * 校验服务端下发的相对路径，防止逃逸出同步集根目录。
 * 与 client-pc/internal/pathutil 保持一致。
 */
object PathUtil {
    private const val MAX_PATH_BYTES = 4096

    private val reservedNames = setOf(
        "CON", "PRN", "AUX", "NUL",
        "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
        "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
        "CONIN$", "CONOUT$", "CLOCK$",
    )

    class InvalidPathException(message: String) : IllegalArgumentException(message)

    fun validate(rel: String) {
        if (rel.isEmpty()) throw InvalidPathException("empty path")
        if (rel.toByteArray(Charsets.UTF_8).size > MAX_PATH_BYTES) {
            throw InvalidPathException("path exceeds $MAX_PATH_BYTES bytes")
        }
        for (c in rel) {
            if (c.code == 0 || c.code < 0x20 || c.code == 0x7f) {
                throw InvalidPathException("path contains a control character")
            }
        }
        if (rel.startsWith("/") || rel.startsWith("\\")) {
            throw InvalidPathException("absolute path is not allowed")
        }
        if (rel.length >= 2 && rel[1] == ':' && rel[0].isAsciiAlpha()) {
            throw InvalidPathException("drive-letter path is not allowed")
        }
        if (rel.contains('\\')) throw InvalidPathException("backslash is not allowed")
        if (rel.contains(':')) throw InvalidPathException("colon/alternate data stream is not allowed")
        for (seg in rel.split('/')) {
            if (seg.isEmpty()) throw InvalidPathException("empty path segment")
            if (seg == "." || seg == "..") throw InvalidPathException("\".\" and \"..\" segments are not allowed")
            if (seg.endsWith(".") || seg.endsWith(" ")) {
                throw InvalidPathException("segment \"$seg\" ends with a dot or space")
            }
            if (seg.toByteArray(Charsets.UTF_8).size > 255) {
                throw InvalidPathException("segment \"$seg\" exceeds 255 bytes")
            }
            if (isReservedName(seg)) throw InvalidPathException("segment \"$seg\" is a reserved name")
        }
    }

    fun isValid(rel: String): Boolean = runCatching { validate(rel) }.isSuccess

    private fun isReservedName(seg: String): Boolean {
        var base = seg.substringBefore('.')
        base = base.trimEnd(' ', '.')
        return reservedNames.contains(base.uppercase())
    }

    private fun Char.isAsciiAlpha(): Boolean = this in 'a'..'z' || this in 'A'..'Z'

    /** 父目录，根目录返回 null。 */
    fun parentOf(rel: String): String? {
        val i = rel.lastIndexOf('/')
        return if (i <= 0) null else rel.substring(0, i)
    }

    fun baseName(rel: String): String = rel.substringAfterLast('/')

    fun extensionOf(base: String): String {
        val i = base.lastIndexOf('.')
        return if (i <= 0) "" else base.substring(i)
    }

    fun stemOf(base: String): String {
        val ext = extensionOf(base)
        return base.substring(0, base.length - ext.length)
    }

    /** 下载中断续传的临时文件名，与 PC 端 state.DownloadTempName 一致。 */
    fun downloadTempName(rel: String, fileId: Long, version: Long): String =
        "$rel.hsync-$fileId-v$version.part"

    /** 判断是否为内部的续传临时文件。 */
    fun isInternalTemp(rel: String): Boolean {
        val base = baseName(rel)
        return base.endsWith(".part") && base.contains(".hsync-")
    }
}
