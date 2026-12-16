package dev.hsync.android.saf

import android.content.Context
import android.database.Cursor
import android.net.Uri
import android.provider.DocumentsContract
import android.provider.DocumentsContract.Document
import dev.hsync.android.core.PathUtil
import java.io.FileNotFoundException
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.ConcurrentHashMap

/**
 * 基于 SAF（Storage Access Framework）的同步根目录实现。
 * 通过 DocumentsContract 直接操作文档树，避免 DocumentFile 的多次 IPC。
 */
class SafFs(private val context: Context, treeUri: Uri) : SyncFs {

    private val resolver = context.contentResolver
    private val authority: String = treeUri.authority
        ?: throw IllegalArgumentException("无效的目录 URI")
    private val tree: Uri = DocumentsContract.buildTreeDocumentUri(authority, DocumentsContract.getTreeDocumentId(treeUri))
    private val rootDocId: String = DocumentsContract.getTreeDocumentId(treeUri)

    /** 相对路径 -> 文档 ID 的缓存，扫描时批量填充。 */
    private val idCache = ConcurrentHashMap<String, String>()
    private val nameCache = ConcurrentHashMap<String, String>()

    init {
        idCache[""] = rootDocId
    }

    override fun describeRoot(): String = tree.toString()

    // ---- 路径解析 ----

    private fun childrenUri(docId: String): Uri =
        DocumentsContract.buildChildDocumentsUriUsingTree(tree, docId)

    private fun documentUri(docId: String): Uri =
        DocumentsContract.buildDocumentUriUsingTree(tree, docId)

    private fun resolve(rel: String): String? {
        if (rel.isEmpty()) return rootDocId
        idCache[rel]?.let { return it }
        val parent = PathUtil.parentOf(rel) ?: ""
        val parentId = resolve(parent) ?: return null
        fillChildren(parent, parentId)
        return idCache[rel]
    }

    private fun fillChildren(rel: String, docId: String) {
        queryChildren(rel, docId, store = true)
    }

    private data class ChildRow(val docId: String, val name: String, val mime: String, val size: Long, val mtime: Long)

    private fun queryChildren(rel: String, docId: String, store: Boolean): List<ChildRow> {
        val projection = arrayOf(
            Document.COLUMN_DOCUMENT_ID,
            Document.COLUMN_DISPLAY_NAME,
            Document.COLUMN_MIME_TYPE,
            Document.COLUMN_SIZE,
            Document.COLUMN_LAST_MODIFIED,
        )
        val rows = ArrayList<ChildRow>()
        try {
            resolver.query(childrenUri(docId), projection, null, null, null)?.use { c ->
                while (c.moveToNext()) {
                    val row = ChildRow(
                        docId = c.getString(0),
                        name = c.getString(1) ?: continue,
                        mime = c.getString(2) ?: "",
                        size = if (c.isNull(3)) 0 else c.getLong(3),
                        mtime = if (c.isNull(4)) 0 else c.getLong(4),
                    )
                    rows.add(row)
                }
            }
        } catch (e: Exception) {
            // 提供方异常（如目录已被删除）时清空相关缓存
            invalidate(rel)
            return emptyList()
        }
        if (store) {
            for (r in rows) {
                val childRel = if (rel.isEmpty()) r.name else "$rel/${r.name}"
                idCache[childRel] = r.docId
                nameCache[childRel] = r.name
            }
        }
        return rows
    }

    private fun invalidate(rel: String) {
        idCache.keys.filter { it == rel || it.startsWith("$rel/") }.forEach { idCache.remove(it) }
        nameCache.keys.filter { it == rel || it.startsWith("$rel/") }.forEach { nameCache.remove(it) }
    }

    // ---- SyncFs ----

    override fun stat(rel: String): NodeInfo? {
        if (rel.isEmpty()) return NodeInfo("", true, 0, 0)
        val docId = resolve(rel) ?: return null
        val projection = arrayOf(Document.COLUMN_MIME_TYPE, Document.COLUMN_SIZE, Document.COLUMN_LAST_MODIFIED)
        return try {
            resolver.query(documentUri(docId), projection, null, null, null)?.use { c ->
                if (!c.moveToFirst()) return@use null
                val mime = c.getString(0) ?: ""
                NodeInfo(
                    path = rel,
                    isDir = mime == Document.MIME_TYPE_DIR,
                    size = if (c.isNull(1)) 0 else c.getLong(1),
                    mtime = if (c.isNull(2)) 0 else c.getLong(2),
                )
            }
        } catch (e: Exception) {
            invalidate(rel)
            null
        }
    }

    override fun list(rel: String): List<NodeInfo> {
        val docId = resolve(rel) ?: return emptyList()
        return queryChildren(rel, docId, store = true).map { r ->
            NodeInfo(
                path = if (rel.isEmpty()) r.name else "$rel/${r.name}",
                isDir = r.mime == Document.MIME_TYPE_DIR,
                size = r.size,
                mtime = r.mtime,
            )
        }
    }

    override fun createDir(rel: String): Boolean {
        if (rel.isEmpty()) return false
        if (resolve(rel) != null) return false
        val parent = PathUtil.parentOf(rel) ?: ""
        val parentId = ensureDir(parent) ?: throw FileNotFoundException("父目录不可用: $parent")
        val name = PathUtil.baseName(rel)
        val created = DocumentsContract.createDocument(resolver, childrenUri(parentId), Document.MIME_TYPE_DIR, name)
            ?: throw FileNotFoundException("创建目录失败: $rel")
        idCache[rel] = DocumentsContract.getDocumentId(created)
        nameCache[rel] = name
        return true
    }

    private fun ensureDir(rel: String): String? {
        if (rel.isEmpty()) return rootDocId
        resolve(rel)?.let { return it }
        return if (createDir(rel)) resolve(rel) else null
    }

    override fun delete(rel: String) {
        if (rel.isEmpty()) return
        if (stat(rel) == null) {
            invalidate(rel)
            return
        }
        if (stat(rel)?.isDir == true) {
            for (child in list(rel)) delete(child.path)
        }
        deleteNode(rel)
        invalidate(rel)
    }

    private fun deleteNode(rel: String) {
        if (rel.isEmpty()) return
        val docId = idCache[rel] ?: resolve(rel) ?: return
        runCatching { DocumentsContract.deleteDocument(resolver, documentUri(docId)) }
    }

    override fun rename(rel: String, newRel: String) {
        val docId = resolve(rel) ?: throw FileNotFoundException("不存在: $rel")
        val newName = PathUtil.baseName(newRel)
        DocumentsContract.renameDocument(resolver, documentUri(docId), newName)
            ?: throw FileNotFoundException("重命名失败: $rel -> $newRel")
        invalidate(rel)
        idCache[newRel] = docId
        nameCache[newRel] = newName
    }

    override fun openRead(rel: String): InputStream {
        val docId = resolve(rel) ?: throw FileNotFoundException("不存在: $rel")
        return resolver.openInputStream(documentUri(docId))
            ?: throw FileNotFoundException("无法读取: $rel")
    }

    override fun openWrite(rel: String): OutputStream {
        val docId = resolve(rel) ?: createFile(rel)
        return resolver.openOutputStream(documentUri(docId), "wt")
            ?: throw FileNotFoundException("无法写入: $rel")
    }

    private fun createFile(rel: String): String {
        val parent = PathUtil.parentOf(rel) ?: ""
        val parentId = ensureDir(parent) ?: throw FileNotFoundException("父目录不可用: $parent")
        val name = PathUtil.baseName(rel)
        val mime = guessMime(name)
        val created = DocumentsContract.createDocument(resolver, childrenUri(parentId), mime, name)
            ?: throw FileNotFoundException("创建文件失败: $rel")
        val docId = DocumentsContract.getDocumentId(created)
        idCache[rel] = docId
        nameCache[rel] = name
        return docId
    }

    override fun copy(srcRel: String, dstRel: String) {
        openRead(srcRel).use { input ->
            openWrite(dstRel).use { output -> input.copyTo(output) }
        }
    }

    /**
     * 递归列出全部节点，扫描用。
     * [prune] 返回 true 的目录不会被展开，避免深入忽略目录导致大量 IPC。
     */
    fun walk(prune: (NodeInfo) -> Boolean = { false }): List<NodeInfo> {
        val out = ArrayList<NodeInfo>()
        val queue = ArrayDeque<String>()
        queue.add("")
        while (queue.isNotEmpty()) {
            val dir = queue.removeFirst()
            for (child in list(dir)) {
                out.add(child)
                if (child.isDir && !prune(child)) queue.add(child.path)
            }
        }
        return out
    }

    private fun guessMime(name: String): String {
        val ext = name.substringAfterLast('.', "").lowercase()
        return when (ext) {
            "jpg", "jpeg" -> "image/jpeg"
            "png" -> "image/png"
            "gif" -> "image/gif"
            "webp" -> "image/webp"
            "heic" -> "image/heic"
            "mp4" -> "video/mp4"
            "mov" -> "video/quicktime"
            "mp3" -> "audio/mpeg"
            "m4a" -> "audio/mp4"
            "pdf" -> "application/pdf"
            "txt" -> "text/plain"
            "json" -> "application/json"
            "zip" -> "application/zip"
            else -> "application/octet-stream"
        }
    }

    @Suppress("unused")
    private fun cursorCount(c: Cursor): Int = c.count
}
