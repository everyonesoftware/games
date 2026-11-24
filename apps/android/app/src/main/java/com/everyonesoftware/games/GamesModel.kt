package com.everyonesoftware.games

import android.app.Application
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

sealed interface Catalog {
    data object Disconnected : Catalog
    data object Loading : Catalog
    data object Failed : Catalog
    data class Ready(val games: List<Game>) : Catalog
}

class GamesModel(app: Application) : AndroidViewModel(app) {
    private val network = GamesNetwork()
    private val preferences = app.getSharedPreferences("games", 0)
    private val catalogState = MutableStateFlow<Catalog>(Catalog.Disconnected)
    val catalog = catalogState.asStateFlow()
    private val updateState = MutableStateFlow<UpdateStatus>(UpdateStatus.Unavailable)
    val update = updateState.asStateFlow()
    private var libraryJob: Job? = null
    var server: String = preferences.getString("server", "").orEmpty()
        private set
    var started = false
        private set

    fun start() {
        if (started) return
        started = true
        refresh()
        checkForUpdates()
    }

    fun setServer(value: String) {
        val url = libraryUrl(value) ?: return
        server = url.newBuilder().encodedPath("/").build().toString().removeSuffix("/")
        preferences.edit().putString("server", server).apply()
        refresh()
    }

    fun disconnect() {
        libraryJob?.cancel()
        server = ""
        preferences.edit().remove("server").apply()
        catalogState.value = Catalog.Disconnected
    }

    fun refresh() {
        val url = libraryUrl(server) ?: return
        libraryJob?.cancel()
        catalogState.value = Catalog.Loading
        libraryJob = viewModelScope.launch {
            catalogState.value = try {
                Catalog.Ready(withContext(Dispatchers.IO) { network.library(url) })
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                Catalog.Failed
            }
        }
    }

    fun checkForUpdates() {
        val feed = BuildConfig.UPDATE_FEED.toHttpUrlOrNull()?.takeIf { it.isHttps } ?: return
        if (updateState.value == UpdateStatus.Checking) return
        updateState.value = UpdateStatus.Checking
        viewModelScope.launch {
            updateState.value = try {
                withContext(Dispatchers.IO) { network.update(feed, BuildConfig.APPLICATION_ID, BuildConfig.VERSION_CODE) }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                UpdateStatus.Failed
            }
        }
    }
}
