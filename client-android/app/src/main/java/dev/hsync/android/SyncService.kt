package dev.hsync.android

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import androidx.core.app.NotificationCompat
import dev.hsync.android.net.WsClient
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.util.concurrent.atomic.AtomicBoolean

/**
 * 前台同步服务：常驻通知 + WebSocket 通知驱动 + 周期兜底同步。
 */
class SyncService : Service() {

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var loopJob: Job? = null
    private var wsJob: Job? = null
    private var ws: WsClient? = null
    private val stopped = AtomicBoolean(false)

    private val app: HsyncApp get() = application as HsyncApp

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            stopSelf()
            return START_NOT_STICKY
        }
        startForegroundCompat()
        if (loopJob?.isActive != true) {
            stopped.set(false)
            loopJob = scope.launch { runLoop() }
        }
        return START_STICKY
    }

    override fun onDestroy() {
        stopped.set(true)
        ws?.close()
        scope.cancel()
        super.onDestroy()
    }

    private fun startForegroundCompat() {
        createChannel()
        val notification = buildNotification("正在同步", "准备中")
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        } else {
            startForeground(NOTIFICATION_ID, notification)
        }
    }

    private suspend fun runLoop() {
        while (!stopped.get() && scope.isActive) {
            val settings = app.engine.settings
            if (!settings.enrolled) {
                delay(5000)
                continue
            }
            if (!settings.paused) {
                runCatching { app.coordinator.syncAll() }
            }
            updateNotification()
            startWebSocket()
            // 周期兜底同步，同时等待 WS 驱动
            delay(POLL_INTERVAL_MS)
        }
    }

    private fun startWebSocket() {
        if (wsJob?.isActive == true) return
        val settings = app.engine.settings
        if (settings.paused || settings.syncSets.isEmpty()) return
        wsJob = scope.launch {
            var backoff = 1000L
            while (!stopped.get() && isActive) {
                val ids = app.engine.settings.syncSets.map { it.id }
                if (ids.isEmpty()) {
                    delay(10000)
                    continue
                }
                ws = WsClient(app.engine.api())
                val closed = kotlinx.coroutines.CompletableDeferred<Unit>()
                ws?.connect(ids, object : WsClient.Listener {
                    override fun onNotify(syncSetId: String, seq: Long) {
                        scope.launch {
                            runCatching { app.coordinator.syncOne(syncSetId) }
                            updateNotification()
                        }
                    }

                    override fun onOpen() {
                        backoff = 1000L
                    }

                    override fun onClosed(reason: String) {
                        closed.complete(Unit)
                    }
                })
                closed.await()
                delay(backoff)
                backoff = if (backoff < 60000) backoff * 2 else 60000
            }
        }
    }

    private fun updateNotification() {
        val statuses = app.engine.statuses.value.values
        val syncing = statuses.filter { it.state == "syncing" }
        val errors = statuses.filter { it.state == "error" }
        val title = when {
            errors.isNotEmpty() -> "同步出错"
            syncing.isNotEmpty() -> "正在同步"
            else -> "同步空闲"
        }
        val text = when {
            syncing.isNotEmpty() -> syncing.joinToString("，") { it.current.ifEmpty { it.name } }
            errors.isNotEmpty() -> errors.first().message
            else -> statuses.joinToString("，") { it.name + " " + it.message }.ifEmpty { "点击查看" }
        }
        val manager = getSystemService(NotificationManager::class.java)
        manager.notify(NOTIFICATION_ID, buildNotification(title, text))
    }

    private fun buildNotification(title: String, text: String): Notification {
        val intent = Intent(this, MainActivity::class.java)
        val pending = PendingIntent.getActivity(
            this, 0, intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        return NotificationCompat.Builder(this, HsyncApp.CHANNEL_ID)
            .setContentTitle(title)
            .setContentText(text)
            .setSmallIcon(android.R.drawable.stat_sys_download_done)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setContentIntent(pending)
            .build()
    }

    private fun createChannel() {
        val manager = getSystemService(NotificationManager::class.java)
        if (manager.getNotificationChannel(HsyncApp.CHANNEL_ID) == null) {
            manager.createNotificationChannel(
                NotificationChannel(HsyncApp.CHANNEL_ID, "同步服务", NotificationManager.IMPORTANCE_LOW).apply {
                    description = "hsync 后台同步状态"
                },
            )
        }
    }

    companion object {
        private const val NOTIFICATION_ID = 1001
        private const val POLL_INTERVAL_MS = 5 * 60 * 1000L

        const val ACTION_START = "dev.hsync.android.START_SYNC"
        const val ACTION_STOP = "dev.hsync.android.STOP_SYNC"

        fun start(context: Context) {
            val intent = Intent(context, SyncService::class.java).setAction(ACTION_START)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                context.startForegroundService(intent)
            } else {
                context.startService(intent)
            }
        }

        fun stop(context: Context) {
            context.startService(Intent(context, SyncService::class.java).setAction(ACTION_STOP))
        }
    }
}
