package dev.hsync.android

import android.app.Application
import dev.hsync.android.storage.SettingsStore
import dev.hsync.android.sync.SyncCoordinator
import dev.hsync.android.sync.SyncEngine

class HsyncApp : Application() {
    lateinit var engine: SyncEngine
        private set
    lateinit var coordinator: SyncCoordinator
        private set

    override fun onCreate() {
        super.onCreate()
        engine = SyncEngine(this, SettingsStore(this))
        coordinator = SyncCoordinator(this, engine)
    }

    companion object {
        const val CHANNEL_ID = "hsync-sync"
    }
}
