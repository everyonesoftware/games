package com.everyonesoftware.games

import android.app.Application
import android.os.SystemClock
import androidx.core.content.edit
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

class GamesModel(app: Application) : AndroidViewModel(app) {
    private val updateNetwork = GamesNetwork()
    private val preferences = app.getSharedPreferences("games", 0)
    private val updateState = MutableStateFlow<UpdateStatus>(UpdateStatus.Unavailable)
    val update = updateState.asStateFlow()
    var server: String = preferences.getString("server", "").orEmpty()
        private set
    private val gate = GamesAccountGate(
        GamesNetwork(elapsed = SystemClock::elapsedRealtime), viewModelScope, AndroidGamesSessionStore(app),
    ) { origin ->
        server = origin.toString().removeSuffix("/")
        preferences.edit { putString("server", server) }
    }
    internal val screen = gate.screen
    private var started = false

    fun start() {
        if (started) return
        started = true
        gate.restore()
        checkForUpdates()
    }

    internal fun signIn(origin: HttpUrl, username: String, password: String) = gate.signIn(origin, username, password)
    internal fun enterForeground() = gate.enterForeground()
    internal fun leaveForeground() = gate.leaveForeground()
    internal fun canShowPrivate() = gate.canShowPrivate()
    fun refresh() = gate.refresh()
    fun retrySession() = gate.retrySession()
    fun signOut() = gate.signOut()

    override fun onCleared() {
        gate.close()
        super.onCleared()
    }

    fun checkForUpdates() {
        val feed = BuildConfig.UPDATE_FEED.toHttpUrlOrNull()?.takeIf { it.isHttps } ?: return
        if (updateState.value == UpdateStatus.Checking) return
        updateState.value = UpdateStatus.Checking
        viewModelScope.launch {
            updateState.value = try {
                withContext(Dispatchers.IO) { updateNetwork.update(feed, BuildConfig.APPLICATION_ID, BuildConfig.VERSION_CODE) }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                UpdateStatus.Failed
            }
        }
    }
}