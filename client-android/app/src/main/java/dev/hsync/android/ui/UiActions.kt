package dev.hsync.android.ui

/** 界面触发的动作，由 MainActivity 实现（涉及 ActivityResult 与 Service）。 */
interface UiActions {
    fun enroll(serverUrl: String, token: String, deviceName: String, done: (String?) -> Unit)
    fun refreshSyncSets(done: (String?) -> Unit)
    fun chooseRoot(syncSetId: String)
    fun importCertificate()
    fun clearCertificate()
    fun syncNow()
    fun startSyncService()
    fun stopSyncService()
    fun setPaused(paused: Boolean)
    fun setAutoStart(enabled: Boolean)
    fun removeSyncSet(id: String)
    fun setIgnorePatterns(syncSetId: String, patterns: List<String>)
    fun resetDevice()
}
