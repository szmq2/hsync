package dev.hsync.android.saf

import java.io.InputStream
import java.io.OutputStream

/** 同步集根目录下的一个节点。 */
data class NodeInfo(
    val path: String,
    val isDir: Boolean,
    val size: Long,
    val mtime: Long,
)

/**
 * 同步引擎使用的本地文件系统抽象。
 * Android 端用 SAF（[SafFs]）实现，便于后续替换为其他实现。
 */
interface SyncFs {
    /** 返回 null 表示不存在。 */
    fun stat(rel: String): NodeInfo?

    /** 列出一个目录的直接子项；不是目录或不存在时返回空列表。 */
    fun list(rel: String): List<NodeInfo>

    /** 创建目录（自动创建父目录），已存在返回 false。 */
    fun createDir(rel: String): Boolean

    /** 递归删除；不存在视为成功。 */
    fun delete(rel: String)

    /** 同目录重命名。 */
    fun rename(rel: String, newRel: String)

    fun openRead(rel: String): InputStream

    /** 打开写入流，会覆盖原内容。 */
    fun openWrite(rel: String): OutputStream

    /** 复制文件（不含目录树）。 */
    fun copy(srcRel: String, dstRel: String)

    /** 用户可见的根位置描述，用于界面展示。 */
    fun describeRoot(): String
}
