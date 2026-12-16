package dev.hsync.android.sync

import android.content.Context
import android.net.Uri
import dev.hsync.android.core.Glob
import dev.hsync.android.core.PathUtil
import dev.hsync.android.net.ApiException
import dev.hsync.android.net.Change
import dev.hsync.android.net.DeleteItem
import dev.hsync.android.net.DeleteRequest
import dev.hsync.android.net.FileEntry
import dev.hsync.android.net.UploadCreateRequest
import dev.hsync.android.net.UploadSession
import dev.hsync.android.saf.NodeInfo
import dev.hsync.android.saf.SafFs
import dev.hsync.android.storage.Entry
import dev.hsync.android.storage.SyncState
import dev.hsync.android.storage.UploadProgress
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import java.io.File
import java.io.InputStream
import java.io.OutputStream
import java.security.MessageDigest
import java.text.SimpleDateFormat
import java.util.Collections
import java.util.Date
import java.util.Locale
import java.util.UUID

private class CursorExpired : Exception("cursor expired")

/** 上传并发数：兼顾 Cloudflare 隧道吞吐与 SAF 并发读写的稳定性。 */
private const val UPLOAD_CONCURRENCY = 3

private class VersionConflict(val current: FileEntry?) : Exception("version conflict")
private class PathConflict(val current: FileEntry?) : Exception("path conflict")

private class UploadTarget(
    val rel: String,
    val baseVersion: Long,
    val size: Long,
    val mtime: Long,
    val hash: String,
)

private class UploadJob(val target: UploadTarget, val pending: UploadProgress?)

/**
 * 单个同步集的同步器。逻辑与 client-pc/internal/syncer 对齐，
 * 差别在于本地文件系统通过 SAF 访问、下载临时文件放在应用缓存目录。
 */
class Syncer(
    private val context: Context,
    private val engine: SyncEngine,
    private val setId: String,
    private val setName: String,
    private val mode: String,
    rootUri: Uri,
    private val ignore: List<String>,
) {
    private val fs = SafFs(context, rootUri)
    private val api get() = engine.api()

    private lateinit var state: SyncState

    private val chunkSize: Long = 1L shl 20

    /** 并行上传时保护 state.entries / state.uploads / 状态落盘。 */
    private val stateLock = Any()

    // 上传速率采样（500ms 窗口）
    private var rateWindowStart = 0L
    private var rateWindowBytes = 0L

    val isPaused: Boolean get() = engine.allPaused()

    suspend fun syncOnce() = withContext(Dispatchers.IO) {
        if (isPaused) {
            engine.setStatus(setId) { it.copy(state = "paused", message = "已暂停") }
            return@withContext
        }
        synchronized(stateLock) {
            rateWindowStart = 0
            rateWindowBytes = 0
        }
        engine.setStatus(setId) {
            it.copy(state = "syncing", message = "正在同步", current = "", uploadBps = 0)
        }
        state = engine.stateStore.load(setId)
        try {
            when {
                mode == MODE_UPLOAD_ONLY -> {
                    state.initialized = true
                    drainChanges()
                }
                !state.initialized -> initialSync()
                else -> {
                    try {
                        pullChanges()
                    } catch (e: CursorExpired) {
                        log("游标已过期，改为全量清单同步")
                        initialSync()
                    }
                }
            }
            pushLocal()
            if (state.cursor > 0) {
                runCatching { api.reportCursor(setId, state.cursor) }
            }
            engine.stateStore.save(state)
            engine.setStatus(setId) {
                it.copy(
                    state = "idle", message = "", lastSyncAt = System.currentTimeMillis(),
                    current = "", uploadBps = 0, pendingUploads = 0, active = emptyList(),
                )
            }
        } catch (e: Exception) {
            engine.stateStore.save(state)
            val msg = describe(e)
            engine.note("[$setId] 同步失败：$msg", "error")
            engine.setStatus(setId) {
                it.copy(
                    state = "error", message = msg, current = "",
                    uploadBps = 0, pendingUploads = 0, active = emptyList(),
                )
            }
        }
    }

    private fun describe(e: Exception): String = when (e) {
        is ApiException -> e.message
        else -> e.message ?: e.javaClass.simpleName
    }

    private fun log(text: String) {
        engine.note("[$setId] $text")
    }

    private fun clearUpload(rel: String) = synchronized(stateLock) { state.uploads.remove(rel) }

    private fun activeStart(path: String, total: Long) {
        engine.setStatus(setId) { st ->
            st.copy(active = st.active.filterNot { it.path == path } + ActiveTransfer(path, 0, total, 0))
        }
    }

    private fun activeProgress(path: String, done: Long, bps: Long) {
        engine.setStatus(setId) { st ->
            st.copy(
                active = st.active.map {
                    if (it.path == path) it.copy(done = done, bps = bps) else it
                },
            )
        }
    }

    private fun activeDone(path: String) {
        engine.setStatus(setId) { st -> st.copy(active = st.active.filterNot { it.path == path }) }
    }

    /**
     * 累计已上传字节并按 500ms 窗口估算速率，用于首页显示实时上传速度。
     */
    private fun recordUploadBytes(bytes: Long) {
        val now = System.currentTimeMillis()
        var bps: Long? = null
        synchronized(stateLock) {
            rateWindowBytes += bytes
            val elapsed = now - rateWindowStart
            bps = when {
                rateWindowStart == 0L || elapsed < 0 -> {
                    rateWindowStart = now
                    rateWindowBytes = 0
                    null
                }
                elapsed >= 500 -> {
                    val value = rateWindowBytes * 1000 / elapsed
                    rateWindowStart = now
                    rateWindowBytes = 0
                    value
                }
                else -> null
            }
        }
        val measured = bps
        engine.setStatus(setId) { st ->
            st.copy(uploadBytes = st.uploadBytes + bytes, uploadBps = measured ?: st.uploadBps)
        }
    }

    // ---- 远端变更 ----

    /** upload_only：只推进游标，不下载。 */
    private fun drainChanges() {
        var guard = 0
        while (guard++ < 10000) {
            val resp = try {
                api.changes(setId, state.cursor, 500)
            } catch (e: ApiException) {
                if (e.code == "cursor_expired") {
                    state.cursor = 0
                    return
                }
                throw e
            }
            for (ch in resp.items) state.cursor = ch.seq
            engine.stateStore.save(state)
            if (!resp.hasMore || resp.items.isEmpty()) return
        }
    }

    private fun initialSync() {
        val remote = ArrayList<FileEntry>()
        var cursor: String? = null
        var snapshot = 0L
        var first = true
        var pages = 0
        while (true) {
            val page = api.manifest(setId, cursor, 500, false)
            if (first) {
                snapshot = page.snapshotSeq
                first = false
            }
            remote += page.items
            val next = page.nextCursor
            if (next.isNullOrEmpty()) break
            cursor = next
            if (++pages > 10000) break
        }
        remote.sortWith(
            compareBy(
                { it.path.count { c -> c == '/' } },
                { if (it.isDir) 0 else 1 },
                { it.path },
            ),
        )
        state.entries.clear()
        state.uploads.clear()
        engine.stateStore.save(state)
        log("全量清单：${remote.size} 个条目，snapshot_seq=$snapshot")
        var applied = 0
        for (e in remote) {
            if (e.deleted) continue
            applyRemoteEntry(e)
            if (++applied % 50 == 0) engine.stateStore.save(state)
        }
        state.initialized = true
        state.cursor = snapshot
        engine.stateStore.save(state)
        pullChanges()
    }

    private fun pullChanges() {
        var guard = 0
        while (guard++ < 10000) {
            val resp = try {
                api.changes(setId, state.cursor, 500)
            } catch (e: ApiException) {
                if (e.code == "cursor_expired") throw CursorExpired()
                throw e
            }
            for (ch in resp.items) {
                applyChange(ch)
                state.cursor = ch.seq
            }
            if (resp.items.isNotEmpty()) engine.stateStore.save(state)
            if (!resp.hasMore || resp.items.isEmpty()) return
        }
    }

    private fun applyChange(ch: Change) {
        when (ch.op) {
            "mkdir" -> applyRemoteEntry(
                FileEntry(
                    fileId = ch.fileId, syncSetId = setId, path = ch.path, kind = "dir",
                    size = 0, contentHash = null, version = ch.version, mtime = ch.mtime,
                ),
            )
            "upsert", "restore" -> applyRemoteEntry(
                FileEntry(
                    fileId = ch.fileId, syncSetId = setId, path = ch.path, kind = ch.kind,
                    size = ch.size, contentHash = ch.contentHash, version = ch.version, mtime = ch.mtime,
                ),
            )
            "delete" -> applyRemoteDelete(ch)
            else -> log("忽略未知变更类型 ${ch.op}")
        }
    }

    /** 让本地与一个远端条目一致。 */
    private fun applyRemoteEntry(e: FileEntry) {
        if (mode == MODE_UPLOAD_ONLY) return
        if (!PathUtil.isValid(e.path)) {
            log("拒绝非法远端路径 ${e.path}")
            return
        }
        if (e.deleted || ignored(e.path, e.isDir)) return
        val stE = state.entries[e.path]
        if (stE != null && stE.version >= e.version) return

        var node = fs.stat(e.path)

        if (e.isDir) {
            if (node != null && !node.isDir) {
                val aside = asidePath(e.path)
                fs.rename(e.path, aside)
                log("远端目录 ${e.path} 覆盖本地文件，已移动到 $aside")
                node = null
            }
            if (node == null) fs.createDir(e.path)
            state.entries[e.path] = Entry(
                fileId = e.fileId, kind = "dir", version = e.version,
                size = 0, mtime = e.mtime, contentHash = "",
                localSize = 0, localMtime = node?.mtime ?: 0, localHash = "", present = true,
            )
            return
        }

        if (node != null && node.isDir) {
            val aside = asidePath(e.path)
            fs.rename(e.path, aside)
            log("远端文件 ${e.path} 覆盖本地目录，已移动到 $aside")
            node = null
        }
        if (node == null) {
            download(e)
            return
        }

        val localHash = hashOf(e.path)
        if (localHash == e.hash) {
            adoptLocal(e, node.size, node.mtime, localHash)
            return
        }
        val localChanged = stE == null || stE.deleted || stE.localHash.isEmpty() || localHash != stE.localHash
        if (!localChanged || mode == MODE_READ_ONLY) {
            download(e)
            return
        }
        // 双向冲突：本地内容存为冲突副本，原路径采用远端版本
        uploadConflictCopy(e.path)
        fs.delete(e.path)
        download(e)
    }

    private fun applyRemoteDelete(ch: Change) {
        if (mode == MODE_UPLOAD_ONLY) return
        if (!PathUtil.isValid(ch.path)) {
            log("拒绝非法删除路径 ${ch.path}")
            return
        }
        if (ignored(ch.path, ch.kind == "dir")) return
        val stE = state.entries[ch.path] ?: return
        if (stE.version >= ch.version) return

        val node = fs.stat(ch.path)
        if (node != null) {
            if (node.isDir) {
                runCatching { fs.delete(ch.path) }
            } else {
                val hash = runCatching { hashOf(ch.path) }.getOrNull()
                if (hash != null && stE.kind == "file" && hash != stE.localHash && mode == MODE_BIDIRECTIONAL) {
                    uploadConflictCopy(ch.path)
                }
                fs.delete(ch.path)
                removeEmptyParents(ch.path)
            }
        }
        state.entries[ch.path] = Entry(
            fileId = ch.fileId, kind = ch.kind, version = ch.version,
            size = ch.size, mtime = ch.mtime, contentHash = "", deleted = true, present = false,
        )
    }

    // ---- 本地变更 ----

    private suspend fun pushLocal() {
        if (mode == MODE_READ_ONLY) {
            restoreReadOnly()
            return
        }
        val local = scanTree()

        val dirs = local.values.filter { it.isDir }
            .sortedWith(compareBy({ it.path.count { c -> c == '/' } }, { it.path }))
        for (d in dirs) {
            val stE = state.entries[d.path]
            if (stE != null && !stE.deleted) continue
            mkdir(d.path)
        }

        val files = local.values.filter { !it.isDir }.sortedBy { it.path }
        val jobs = ArrayList<UploadJob>()
        for (f in files) {
            val job = planLocalFile(f) ?: continue
            jobs.add(job)
        }
        uploadJobs(jobs)

        // 本地删除传播
        for ((rel, stE) in state.entries.toList()) {
            if (!PathUtil.isValid(rel)) continue
            if (stE.deleted || !stE.present) continue
            if (local.containsKey(rel)) continue
            if (ignored(rel, stE.isDir)) continue
            if (pendingTempFor(rel, stE) != null) {
                // 有未完成的下载，续传而不是当成删除
                download(fileEntryOf(stE, rel))
                continue
            }
            propagateLocalDelete(rel, stE)
        }
    }

    private fun mkdir(rel: String) {
        val entry = try {
            api.mkdir(setId, rel, 0)
        } catch (e: ApiException) {
            when {
                e.code == "path_conflict" -> {
                    val current = e.current
                    if (current != null && current.isDir) {
                        state.entries[rel] = Entry(
                            fileId = current.fileId, kind = "dir", version = current.version,
                            mtime = current.mtime, localMtime = fs.stat(rel)?.mtime ?: 0, present = true,
                        )
                        return
                    }
                    if (current != null && !current.isDir) {
                        val aside = asidePath(rel)
                        fs.rename(rel, aside)
                        log("远端文件 $rel 覆盖本地目录，已移动到 $aside")
                        download(current)
                        return
                    }
                    return
                }
                else -> throw e
            }
        }
        state.entries[rel] = Entry(
            fileId = entry?.fileId ?: 0, kind = "dir", version = entry?.version ?: 1,
            mtime = entry?.mtime ?: 0, localMtime = fs.stat(rel)?.mtime ?: 0, present = true,
        )
    }

    private fun planLocalFile(le: NodeInfo): UploadJob? {
        val rel = le.path
        val stE = state.entries[rel]

        if (stE != null && !stE.deleted && stE.isDir) {
            uploadConflictCopy(rel)
            fs.delete(rel)
            fs.createDir(rel)
            state.entries[rel] = stE.copy(localMtime = le.mtime, present = true)
            return null
        }
        if (stE != null && !stE.deleted && stE.present && !stE.isDir &&
            le.size == stE.localSize && le.mtime == stE.localMtime
        ) {
            return null
        }
        val hash = hashOf(rel)
        if (stE != null && !stE.deleted && !stE.isDir && hash == stE.localHash) {
            state.entries[rel] = stE.copy(localSize = le.size, localMtime = le.mtime, present = true)
            return null
        }
        val base = if (stE != null && !stE.deleted && !stE.isDir) stE.version else 0L
        val target = UploadTarget(rel, base, le.size, le.mtime, hash)
        val pending = state.uploads[rel]?.takeIf {
            it.size == target.size && it.mtime == target.mtime && it.hash == target.hash &&
                it.baseVersion == target.baseVersion && it.chunkSize == chunkSize
        }
        return UploadJob(target, pending)
    }

    private fun propagateLocalDelete(rel: String, stE: Entry) {
        if (!PathUtil.isValid(rel)) return
        if (mode == MODE_UPLOAD_ONLY) {
            state.entries[rel] = stE.copy(present = false)
            return
        }
        var req = DeleteRequest(
            items = listOf(DeleteItem(stE.fileId, stE.version)),
            recursive = stE.isDir,
        )
        val resp = try {
            api.deleteEntries(setId, req)
        } catch (e: ApiException) {
            if (e.code == "confirmation_required") {
                // 手机端默认不自动确认批量删除，交由用户在 PC 端或设置中处理
                log("删除 $rel 需要确认：影响 ${e.affectedFiles} 个文件（阈值 ${e.threshold}）")
                return
            }
            throw e
        }
        for (de in resp.errors) {
            when {
                de.code == "not_found" -> state.entries[rel] = stE.copy(deleted = true, present = false)
                de.code == "version_mismatch" && de.current?.deleted == true ->
                    state.entries[rel] = stE.copy(
                        fileId = de.current.fileId, version = de.current.version,
                        deleted = true, present = false,
                    )
                de.current != null && !de.current.deleted -> applyRemoteEntry(de.current)
                else -> log("删除 $rel 失败：${de.code} ${de.message}")
            }
        }
        if (resp.deletedFiles + resp.deletedDirs > 0) {
            state.entries[rel] = stE.copy(version = stE.version + 1, deleted = true, present = false)
            if (stE.isDir) {
                val prefix = "$rel/"
                state.entries.keys.filter { it.startsWith(prefix) }.forEach { state.entries.remove(it) }
            }
            log("已在服务端删除 $rel")
        }
    }

    /** read_only：以服务端为准，覆盖本地修改与删除。 */
    private fun restoreReadOnly() {
        for ((rel, e) in state.entries.toList()) {
            if (!PathUtil.isValid(rel) || e.deleted || ignored(rel, e.isDir)) continue
            val node = fs.stat(rel)
            if (e.isDir) {
                if (node != null && !node.isDir) {
                    val aside = asidePath(rel)
                    fs.rename(rel, aside)
                    log("只读：本地文件 $rel 已移动到 $aside")
                }
                if (fs.stat(rel) == null) fs.createDir(rel)
                continue
            }
            if (node != null && node.isDir) {
                val aside = asidePath(rel)
                fs.rename(rel, aside)
                log("只读：本地目录 $rel 已移动到 $aside")
            }
            val cur = fs.stat(rel)
            if (cur == null) {
                download(fileEntryOf(e, rel))
                continue
            }
            if (cur.size == e.localSize && cur.mtime == e.localMtime) continue
            val h = hashOf(rel)
            if (h != e.contentHash) {
                download(fileEntryOf(e, rel))
            } else {
                state.entries[rel] = e.copy(localSize = cur.size, localMtime = cur.mtime, localHash = h, present = true)
            }
        }
    }

    // ---- 扫描 ----

    private fun scanTree(): Map<String, NodeInfo> {
        val out = LinkedHashMap<String, NodeInfo>()
        for (n in fs.walk { ignored(it.path, true) }) {
            if (n.isDir) {
                if (ignored(n.path, true)) continue
                out[n.path] = n
            } else {
                if (PathUtil.isInternalTemp(n.path) || ignored(n.path, false)) continue
                out[n.path] = n
            }
        }
        return out
    }

    private fun ignored(rel: String, isDir: Boolean): Boolean = Glob.matches(ignore, rel, isDir)

    // ---- 上传 ----

    private fun uploadFile(rel: String, baseVersion: Long): FileEntry {
        val node = fs.stat(rel) ?: throw IllegalStateException("$rel 不存在")
        if (node.isDir) throw IllegalStateException("$rel 不是普通文件")
        val target = UploadTarget(rel, baseVersion, node.size, node.mtime, hashOf(rel))
        val pending = state.uploads[rel]?.takeIf {
            it.size == target.size && it.mtime == target.mtime && it.hash == target.hash &&
                it.baseVersion == target.baseVersion && it.chunkSize == chunkSize
        }
        val entry = runUpload(target, pending) { p ->
            synchronized(stateLock) {
                state.uploads[rel] = p
                engine.stateStore.save(state)
            }
        }.also { activeDone(rel) } ?: throw IllegalStateException("complete 未返回文件条目")
        synchronized(stateLock) {
            state.uploads.remove(rel)
            setUploaded(rel, entry, target.size, target.mtime, target.hash)
            engine.stateStore.save(state)
        }
        log("已上传 $rel（v${entry.version}，${target.size} 字节）")
        return entry
    }

    /**
     * 并发上传（与 client-pc 一致的思路），默认 [UPLOAD_CONCURRENCY] 个 worker。
     * 冲突项在全部上传完成后统一处理，避免与并发中的写操作交叉。
     */
    private suspend fun uploadJobs(jobs: List<UploadJob>) {
        if (jobs.isEmpty()) return
        engine.setStatus(setId) { it.copy(pendingUploads = jobs.size) }
        val conflicts = Collections.synchronizedList(ArrayList<Pair<UploadJob, Exception>>())
        val failures = Collections.synchronizedList(ArrayList<Exception>())
        val workers = minOf(UPLOAD_CONCURRENCY, jobs.size)
        coroutineScope {
            val gate = Semaphore(workers)
            jobs.map { job ->
                async(Dispatchers.IO) {
                    gate.withPermit { runUploadJob(job, conflicts, failures) }
                }
            }.awaitAll()
        }
        if (failures.isNotEmpty()) throw failures.first()
        for ((job, err) in conflicts) {
            when (err) {
                is VersionConflict -> resolveUploadConflict(job.target.rel, err.current)
                is PathConflict -> resolvePathConflict(job.target.rel, err.current)
            }
        }
    }

    private fun runUploadJob(
        job: UploadJob,
        conflicts: MutableList<Pair<UploadJob, Exception>>,
        failures: MutableList<Exception>,
    ) {
        val result = runCatching {
            runUpload(job.target, job.pending) { p ->
                synchronized(stateLock) {
                    state.uploads[job.target.rel] = p
                    engine.stateStore.save(state)
                }
            }
        }
        activeDone(job.target.rel)
        engine.setStatus(setId) { it.copy(pendingUploads = (it.pendingUploads - 1).coerceAtLeast(0)) }
        result.onSuccess { entry ->
            if (entry == null) {
                failures.add(IllegalStateException("complete 未返回文件条目"))
                return
            }
            synchronized(stateLock) {
                state.uploads.remove(job.target.rel)
                setUploaded(job.target.rel, entry, job.target.size, job.target.mtime, job.target.hash)
                engine.stateStore.save(state)
            }
            log("已上传 ${job.target.rel}（v${entry.version}，${job.target.size} 字节）")
        }.onFailure { err ->
            val mapped = mapUploadError(err as? Exception ?: Exception(err))
            if (mapped is VersionConflict || mapped is PathConflict) {
                conflicts.add(job to mapped)
            } else {
                failures.add(mapped)
            }
        }
    }

    private fun runUpload(target: UploadTarget, pendingIn: UploadProgress?, persist: (UploadProgress) -> Unit): FileEntry? {
        var pending = pendingIn
        for (attempt in 0 until 3) {
            var session: UploadSession? = null
            if (pending != null) {
                val cur = runCatching { api.getUpload(pending.uploadId) }.getOrNull()
                if (cur != null && cur.status == "open") {
                    session = cur
                } else if (cur != null && cur.status == "completed" && cur.file != null) {
                    clearUpload(target.rel)
                    return cur.file
                }
            }
            if (session == null) {
                pending = UploadProgress(
                    uploadId = UUID.randomUUID().toString(),
                    path = target.rel,
                    baseVersion = target.baseVersion,
                    size = target.size,
                    mtime = target.mtime,
                    hash = target.hash,
                    chunkSize = chunkSize,
                )
                val created = try {
                    api.createUpload(
                        setId,
                        UploadCreateRequest(
                            uploadId = pending.uploadId,
                            path = target.rel,
                            baseVersion = target.baseVersion,
                            size = target.size,
                            mtime = target.mtime,
                            chunkSize = chunkSize,
                            contentHash = target.hash,
                        ),
                    )
                } catch (e: Exception) {
                    throw mapUploadError(e)
                }
                session = created
                pending = pending.copy(received = created.receivedParts)
                persist(pending)
            }

            val received = session.receivedParts.toHashSet()
            try {
                uploadParts(session, received) { idx ->
                    pending = pending!!.copy(received = pending!!.received + idx)
                    persist(pending!!)
                }
            } catch (e: Exception) {
                if (e is ApiException && (e.code == "upload_expired" || e.code == "upload_aborted")) {
                    clearUpload(target.rel)
                    pending = null
                    continue
                }
                throw mapUploadError(e)
            }

            val entry = try {
                api.completeUpload(session.uploadId, target.hash)
            } catch (e: Exception) {
                val mapped = mapUploadError(e)
                if (mapped is VersionConflict) {
                    clearUpload(target.rel)
                    throw mapped
                }
                if (e is ApiException && (e.code == "upload_expired" || e.code == "upload_aborted" || e.code == "upload_incomplete")) {
                    clearUpload(target.rel)
                    pending = null
                    continue
                }
                throw mapped
            }
            clearUpload(target.rel)
            return entry
        }
        throw IllegalStateException("上传 ${target.rel} 重试后失败")
    }

    private fun uploadParts(session: UploadSession, received: MutableSet<Int>, onPart: (Int) -> Unit) {
        if (session.size <= 0) return
        val count = ((session.size + session.chunkSize - 1) / session.chunkSize).toInt()
        val buf = ByteArray(session.chunkSize.toInt())
        var sent = (received.size.toLong() * session.chunkSize).coerceAtMost(session.size)
        val startTs = System.currentTimeMillis()
        activeStart(session.path, session.size)
        activeProgress(session.path, sent, 0)
        fs.openRead(session.path).use { input ->
            for (i in 0 until count) {
                val offset = i.toLong() * session.chunkSize
                val want = minOf(session.chunkSize, session.size - offset).toInt()
                val read = readFully(input, buf, want)
                if (received.contains(i)) continue
                if (read != want) throw IllegalStateException("读取 ${session.path} 第 $i 块失败")
                val chunk = buf.copyOf(read)
                api.putPart(session.uploadId, i, chunk, sha256Hex(chunk))
                received.add(i)
                sent = (sent + read).coerceAtMost(session.size)
                recordUploadBytes(chunk.size.toLong())
                val elapsed = (System.currentTimeMillis() - startTs).coerceAtLeast(1)
                activeProgress(session.path, sent, sent * 1000 / elapsed)
                onPart(i)
            }
        }
    }

    private fun readFully(input: InputStream, buf: ByteArray, want: Int): Int {
        var off = 0
        while (off < want) {
            val n = input.read(buf, off, want - off)
            if (n < 0) break
            off += n
        }
        return off
    }

    private fun setUploaded(rel: String, e: FileEntry, size: Long, mtime: Long, hash: String) {
        state.entries[rel] = Entry(
            fileId = e.fileId, kind = e.kind, version = e.version,
            size = e.size, mtime = e.mtime, contentHash = e.hash,
            localSize = size, localMtime = mtime, localHash = hash, present = true,
        )
    }

    private fun mapUploadError(err: Exception): Exception {
        if (err is ApiException) {
            if (err.code == "version_mismatch") return VersionConflict(err.current)
            if (err.code == "path_conflict") return PathConflict(err.current)
        }
        return err
    }

    // ---- 冲突 ----

    private fun resolveUploadConflict(rel: String, current: FileEntry?) {
        val localHash = hashOf(rel)
        if (current != null && !current.deleted && !current.isDir && current.hash == localHash) {
            val node = fs.stat(rel)
            adoptLocal(current, node?.size ?: 0, node?.mtime ?: 0, localHash)
            log("冲突已消解：远端已有相同内容 $rel")
            return
        }
        if (current != null && current.deleted) {
            uploadConflictCopy(rel)
            fs.delete(rel)
            state.entries[rel] = Entry(
                fileId = current.fileId, kind = current.kind, version = current.version,
                size = current.size, mtime = current.mtime, deleted = true, present = false,
            )
            return
        }
        if (current == null) {
            state.entries.remove(rel)
            uploadFile(rel, 0)
            return
        }
        uploadConflictCopy(rel)
        if (current.isDir) {
            fs.delete(rel)
            fs.createDir(rel)
            state.entries[rel] = Entry(
                fileId = current.fileId, kind = "dir", version = current.version,
                mtime = current.mtime, present = true,
            )
            return
        }
        fs.delete(rel)
        download(current)
    }

    private fun resolvePathConflict(rel: String, current: FileEntry?) {
        if (current == null) {
            state.entries.remove(rel)
            uploadFile(rel, 0)
            return
        }
        if (current.isDir) {
            uploadConflictCopy(rel)
            fs.delete(rel)
            fs.createDir(rel)
            state.entries[rel] = Entry(
                fileId = current.fileId, kind = "dir", version = current.version,
                mtime = current.mtime, present = true,
            )
            return
        }
        val h = hashOf(rel)
        if (h == current.hash) {
            val node = fs.stat(rel)
            adoptLocal(current, node?.size ?: 0, node?.mtime ?: 0, h)
            return
        }
        uploadConflictCopy(rel)
        fs.delete(rel)
        download(current)
    }

    private fun uploadConflictCopy(rel: String): String? {
        if (!PathUtil.isValid(rel)) return null
        for (attempt in 0 until 100) {
            val cp = conflictPath(rel, attempt)
            if (!PathUtil.isValid(cp)) return null
            if (fs.stat(cp) != null) continue
            if (state.entries.containsKey(cp)) continue
            fs.copy(rel, cp)
            try {
                uploadFile(cp, 0)
            } catch (e: Exception) {
                fs.delete(cp)
                if (e is VersionConflict || e is PathConflict) continue
                throw e
            }
            log("已创建冲突副本：$rel -> $cp")
            engine.setStatus(setId) { it.copy(conflicts = it.conflicts + 1) }
            return cp
        }
        return null
    }

    private fun conflictPath(rel: String, attempt: Int): String {
        val parent = PathUtil.parentOf(rel)
        val base = PathUtil.baseName(rel)
        val ext = PathUtil.extensionOf(base)
        val stem = PathUtil.stemOf(base)
        val suffix = if (attempt > 0) "-${attempt + 1}" else ""
        val name = "$stem (conflict ${deviceLabel()} ${nowStamp()})$suffix$ext"
        return if (parent == null) name else "$parent/$name"
    }

    private fun deviceLabel(): String {
        var name = engine.settings.deviceName.ifEmpty { "android" }
            .replace(Regex("[^A-Za-z0-9._-]+"), "_")
            .trim('.', '_', '-')
        if (name.isEmpty()) name = "device"
        return name.take(32)
    }

    private fun nowStamp(): String =
        SimpleDateFormat("yyyyMMdd-HHmmss", Locale.US).format(Date())

    private fun asidePath(rel: String): String {
        val parent = PathUtil.parentOf(rel)
        val base = PathUtil.baseName(rel)
        val ext = PathUtil.extensionOf(base)
        val stem = PathUtil.stemOf(base)
        val stamp = nowStamp()
        for (i in 0 until 100) {
            val suffix = if (i > 0) "-${i + 1}" else ""
            val name = "$stem.hsync-local-$stamp$suffix$ext"
            val candidate = if (parent == null) name else "$parent/$name"
            if (!PathUtil.isValid(candidate)) continue
            if (fs.stat(candidate) == null) return candidate
        }
        return if (parent == null) "$stem.hsync-local-$stamp$ext" else "$parent/$stem.hsync-local-$stamp$ext"
    }

    // ---- 下载 ----

    private fun download(e: FileEntry) {
        if (e.isDir) return
        if (!PathUtil.isValid(e.path)) throw IllegalArgumentException("非法远端路径 ${e.path}")
        val parent = PathUtil.parentOf(e.path)
        if (parent != null && fs.stat(parent)?.isDir != true) {
            fs.createDir(parent)
        }
        engine.setStatus(setId) { it.copy(current = "下载 ${e.path}") }
        val tmp = tempFileFor(e)
        val etag = "\"f${e.fileId}-v${e.version}-${e.hash}\""

        for (attempt in 0 until 3) {
            var offset = if (tmp.exists() && tmp.length() <= e.size) tmp.length() else 0L
            if (tmp.exists() && tmp.length() > e.size) tmp.delete()
            if (offset == e.size && e.size > 0) {
                if (sha256File(tmp) == e.hash) {
                    installDownloaded(e, tmp)
                    return
                }
                tmp.delete()
                offset = 0
            }
            val result = try {
                FileOutputStreamAppend(tmp, offset).use { out ->
                    api.download(setId, e.fileId, e.version, offset, etag, out) { done ->
                        engine.setStatus(setId) {
                            it.copy(current = "下载 ${e.path}（${(offset + done) / 1024} KB）")
                        }
                    }
                }
            } catch (ex: Exception) {
                tmp.delete()
                if (ex is ApiException && ex.code == "version_not_current") throw ex
                throw ex
            }
            if (result.status == 200 && offset > 0) {
                // 服务端忽略了 Range，临时文件内有重复数据
                tmp.delete()
                continue
            }
            val h = sha256File(tmp)
            if (h != e.hash) {
                tmp.delete()
                if (attempt < 2) continue
                throw IllegalStateException("下载 ${e.path} 哈希不匹配")
            }
            installDownloaded(e, tmp)
            return
        }
        throw IllegalStateException("下载 ${e.path} 重试后失败")
    }

    private fun FileOutputStreamAppend(file: File, offset: Long): OutputStream {
        val fos = java.io.FileOutputStream(file, offset > 0)
        if (offset > 0) fos.channel.position(offset)
        return java.io.BufferedOutputStream(fos, 64 * 1024)
    }

    private fun installDownloaded(e: FileEntry, tmp: File) {
        if (fs.stat(e.path) != null) fs.delete(e.path)
        fs.openWrite(e.path).use { out ->
            tmp.inputStream().use { input -> input.copyTo(out) }
        }
        tmp.delete()
        val node = fs.stat(e.path)
        adoptLocal(e, node?.size ?: e.size, node?.mtime ?: e.mtime, e.hash)
        engine.setStatus(setId) {
            it.copy(downloadBytes = it.downloadBytes + (node?.size ?: e.size))
        }
        log("已下载 ${e.path}（v${e.version}，${node?.size ?: e.size} 字节）")
    }

    /** 缓存目录中的续传临时文件。 */
    private fun tempFileFor(e: FileEntry): File {
        val dir = File(engine.cacheDir, "download/$setId").apply { mkdirs() }
        val name = sha256Hex("${e.path}|${e.fileId}|${e.version}".toByteArray()).take(40) + ".part"
        return File(dir, name)
    }

    private fun pendingTempFor(rel: String, stE: Entry): File? {
        val e = fileEntryOf(stE, rel)
        val f = tempFileFor(e)
        return if (f.exists() && f.length() > 0) f else null
    }

    private fun fileEntryOf(e: Entry, rel: String): FileEntry = FileEntry(
        fileId = e.fileId, syncSetId = setId, path = rel, kind = e.kind,
        size = e.size, contentHash = e.contentHash.ifEmpty { null },
        version = e.version, mtime = e.mtime,
    )

    private fun adoptLocal(e: FileEntry, size: Long, mtime: Long, hash: String) {
        state.entries[e.path] = Entry(
            fileId = e.fileId, kind = e.kind, version = e.version,
            size = e.size, mtime = e.mtime, contentHash = e.hash,
            localSize = size, localMtime = mtime, localHash = hash, present = true,
        )
    }

    // ---- 工具 ----

    private fun hashOf(rel: String): String = fs.openRead(rel).use { digest(it) }

    private fun sha256File(file: File): String = file.inputStream().use { digest(it) }

    private fun digest(input: InputStream): String {
        val md = MessageDigest.getInstance("SHA-256")
        val buf = ByteArray(128 * 1024)
        while (true) {
            val n = input.read(buf)
            if (n < 0) break
            md.update(buf, 0, n)
        }
        return md.digest().toHex()
    }

    private fun sha256Hex(bytes: ByteArray): String = MessageDigest.getInstance("SHA-256").digest(bytes).toHex()

    private fun ByteArray.toHex(): String {
        val sb = StringBuilder(size * 2)
        for (b in this) sb.append("%02x".format(b))
        return sb.toString()
    }

    private fun removeEmptyParents(rel: String) {
        var dir = PathUtil.parentOf(rel)
        while (dir != null) {
            val children = fs.list(dir)
            if (children.isNotEmpty()) return
            runCatching { fs.delete(dir) }
            dir = PathUtil.parentOf(dir)
        }
    }

    companion object {
        const val MODE_BIDIRECTIONAL = "bidirectional"
        const val MODE_READ_ONLY = "read_only"
        const val MODE_UPLOAD_ONLY = "upload_only"
    }
}
