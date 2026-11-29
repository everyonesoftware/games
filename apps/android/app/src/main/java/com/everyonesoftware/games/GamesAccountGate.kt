package com.everyonesoftware.games

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl

internal sealed interface Catalog {
    data object Loading : Catalog
    data object Failed : Catalog
    data class Ready(val games: List<Game>) : Catalog
}

internal sealed interface GamesScreen {
    data class SignedOut(val pending: Boolean = false, val problem: SignInProblem? = null) : GamesScreen
    data object CheckingSession : GamesScreen
    data class SignedIn(val account: Account, val catalog: Catalog) : GamesScreen
}

internal enum class SignInProblem { REJECTED, THROTTLED, UNAVAILABLE, SESSION_ENDED, SESSION_UNVERIFIED }

// Access, retained catalog, and job ownership are confined to the model's main scope.
internal class GamesAccountGate(
    private val network: GamesNetwork,
    private val scope: CoroutineScope,
    private val rememberOrigin: (HttpUrl) -> Unit,
) {
    private val screenState = MutableStateFlow<GamesScreen>(GamesScreen.SignedOut())
    val screen = screenState.asStateFlow()
    private var session: GamesSession? = null
    private var catalog: Catalog = Catalog.Loading
    private var foreground = true
    private var closed = false
    private var loginJob: Job? = null
    private var libraryJob: Job? = null
    private var validationJob: Job? = null
    private var expiryJob: Job? = null

    fun leaveForeground() {
        foreground = false
        val signedIn = session ?: return
        if (expireIfNeeded(signedIn)) return
        cancelPrivateReads()
        screenState.value = GamesScreen.CheckingSession
    }

    fun enterForeground() {
        if (foreground || closed) return
        foreground = true
        session?.let(::revalidate)
    }

    fun canShowPrivate(): Boolean {
        val signedIn = session ?: return false
        return !expireIfNeeded(signedIn) && foreground && screenState.value is GamesScreen.SignedIn
    }

    fun signIn(origin: HttpUrl, username: String, password: String) {
        val signedOut = screenState.value as? GamesScreen.SignedOut ?: return
        if (signedOut.pending || closed || !foreground) return
        screenState.value = GamesScreen.SignedOut(pending = true)
        loginJob = scope.launch {
            val signedIn = try {
                network.login(origin, username, password)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                currentCoroutineContext().ensureActive()
                val problem = when ((e as? GamesHttpException)?.status) {
                    401 -> SignInProblem.REJECTED
                    429 -> SignInProblem.THROTTLED
                    else -> SignInProblem.UNAVAILABLE
                }
                screenState.value = GamesScreen.SignedOut(problem = problem)
                return@launch
            }
            session = signedIn
            if (expireIfNeeded(signedIn)) return@launch
            rememberOrigin(origin)
            scheduleExpiry(signedIn)
            if (foreground) reveal(signedIn) else screenState.value = GamesScreen.CheckingSession
        }
    }

    fun signOut() {
        val signedIn = session ?: return
        clearSession(keepTokenForLogout = true)
        scope.launch(start = CoroutineStart.UNDISPATCHED) {
            // Clearing the UI does not wait for this bounded revocation attempt.
            withContext(NonCancellable) { runCatching { network.logout(signedIn) } }
        }
    }

    fun refresh() {
        if (!canShowPrivate() || libraryJob?.isActive == true) return
        session?.let(::loadLibrary)
    }

    fun close() {
        closed = true
        loginJob?.cancel()
        loginJob = null
        clearSession()
    }

    private fun cancelPrivateReads() {
        libraryJob?.cancel()
        libraryJob = null
        validationJob?.cancel()
        validationJob = null
    }

    private fun clearSession(problem: SignInProblem? = null, keepTokenForLogout: Boolean = false) {
        cancelPrivateReads()
        expiryJob?.cancel()
        expiryJob = null
        if (!keepTokenForLogout) session?.invalidate()
        session = null
        catalog = Catalog.Loading
        screenState.value = GamesScreen.SignedOut(problem = problem)
    }

    private fun expireIfNeeded(signedIn: GamesSession): Boolean {
        if (signedIn.remainingMillis() > 0L) return false
        clearSession(SignInProblem.SESSION_ENDED)
        return true
    }

    private fun scheduleExpiry(signedIn: GamesSession) {
        expiryJob?.cancel()
        expiryJob = scope.launch {
            while (session === signedIn && !expireIfNeeded(signedIn)) {
                // Use the actual deadline, but also recheck after wall clock adjustments.
                delay(signedIn.remainingMillis().coerceIn(1L, 30_000L))
            }
        }
    }

    private fun revalidate(signedIn: GamesSession) {
        if (expireIfNeeded(signedIn)) return
        screenState.value = GamesScreen.CheckingSession
        validationJob = scope.launch {
            val info = try {
                network.revalidate(signedIn)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                currentCoroutineContext().ensureActive()
                if (session === signedIn && foreground && !expireIfNeeded(signedIn)) {
                    val problem = if ((e as? GamesHttpException)?.status == 401) SignInProblem.SESSION_ENDED
                        else SignInProblem.SESSION_UNVERIFIED
                    clearSession(problem)
                }
                return@launch
            }
            currentCoroutineContext().ensureActive()
            if (session !== signedIn || !foreground || expireIfNeeded(signedIn)) return@launch
            signedIn.confirm(info)
            if (expireIfNeeded(signedIn)) return@launch
            scheduleExpiry(signedIn)
            reveal(signedIn)
        }
    }

    private fun reveal(signedIn: GamesSession) {
        if (catalog is Catalog.Loading) loadLibrary(signedIn)
        else screenState.value = GamesScreen.SignedIn(signedIn.account, catalog)
    }

    private fun loadLibrary(signedIn: GamesSession) {
        catalog = Catalog.Loading
        screenState.value = GamesScreen.SignedIn(signedIn.account, catalog)
        libraryJob = scope.launch {
            val result = try {
                Catalog.Ready(network.library(signedIn))
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                currentCoroutineContext().ensureActive()
                if ((e as? GamesHttpException)?.status == 401) {
                    if (session === signedIn && foreground) clearSession(SignInProblem.SESSION_ENDED)
                    return@launch
                }
                Catalog.Failed
            }
            currentCoroutineContext().ensureActive()
            if (session === signedIn && foreground && !expireIfNeeded(signedIn)) {
                catalog = result
                screenState.value = GamesScreen.SignedIn(signedIn.account, catalog)
            }
        }
    }
}
