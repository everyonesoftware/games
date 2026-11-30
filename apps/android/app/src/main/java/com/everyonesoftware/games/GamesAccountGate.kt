package com.everyonesoftware.games

import java.io.IOException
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
    data object SessionUnavailable : GamesScreen
    data object SigningOut : GamesScreen
    data object SignOutUnconfirmed : GamesScreen
    data class SignedIn(val account: Account, val catalog: Catalog) : GamesScreen
}

internal enum class SignInProblem { REJECTED, THROTTLED, UNAVAILABLE, SESSION_ENDED, SESSION_UNVERIFIED }

internal interface GamesSessionStore {
    fun load(): String?
    fun save(value: String)
    fun clear()
}

// Access, retained catalog, and job ownership are confined to the model's main scope.
internal class GamesAccountGate(
    private val network: GamesNetwork,
    private val scope: CoroutineScope,
    private val store: GamesSessionStore? = null,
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
    private class PendingSignOut(var revoke: (suspend () -> Unit)?, val remoteCanConfirm: Boolean)
    private var pendingSignOut: PendingSignOut? = null
    // A failed replacement save and clear can leave a different session on disk.
    private var savedSessionMayDiffer = false

    fun restore() {
        if (closed || !foreground || session != null || pendingSignOut != null ||
            (screenState.value as? GamesScreen.SignedOut)?.pending == true) return
        val saved = runCatching { store?.load()?.let(network::restore) }.getOrElse {
            forgetSavedSession()
            return
        } ?: return
        session = saved
        savedSessionMayDiffer = false
        revalidate(saved)
    }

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
        session?.let(::revalidate) ?: restore()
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
            savedSessionMayDiffer = store != null
            saveSession(signedIn)
            scheduleExpiry(signedIn)
            if (foreground) reveal(signedIn) else screenState.value = GamesScreen.CheckingSession
        }
    }

    fun signOut() {
        if (closed || !foreground || screenState.value == GamesScreen.SigningOut) return
        val pending = pendingSignOut ?: run {
            val signedIn = session ?: return
            val revoke = runCatching { network.prepareLogout(signedIn) }.getOrNull()
            discardSession()
            PendingSignOut(revoke, remoteCanConfirm = !savedSessionMayDiffer).also { pendingSignOut = it }
        }
        screenState.value = GamesScreen.SigningOut
        if (forgetSavedSession()) finishSignOut()
        val revoke = pending.revoke
        if (revoke == null) {
            if (pendingSignOut === pending) screenState.value = GamesScreen.SignOutUnconfirmed
            return
        }
        scope.launch(start = CoroutineStart.UNDISPATCHED) {
            // After local removal this is best effort only; it cannot change newer state.
            val revoked = withContext(NonCancellable) { runCatching { revoke() }.isSuccess }
            if (closed || pendingSignOut !== pending) return@launch
            if (revoked) {
                pending.revoke = null
                if (pending.remoteCanConfirm) {
                    finishSignOut()
                    return@launch
                }
            }
            screenState.value = GamesScreen.SignOutUnconfirmed
        }
    }

    private fun finishSignOut() {
        pendingSignOut = null
        screenState.value = GamesScreen.SignedOut()
    }

    fun refresh() {
        if (!canShowPrivate() || libraryJob?.isActive == true) return
        session?.let(::loadLibrary)
    }

    fun retrySession() {
        if (foreground && screenState.value == GamesScreen.SessionUnavailable) session?.let(::revalidate)
    }

    fun close() {
        closed = true
        loginJob?.cancel()
        loginJob = null
        pendingSignOut = null
        clearSession(forgetStored = false)
    }

    private fun cancelPrivateReads() {
        libraryJob?.cancel()
        libraryJob = null
        validationJob?.cancel()
        validationJob = null
    }

    private fun discardSession() {
        cancelPrivateReads()
        expiryJob?.cancel()
        expiryJob = null
        session?.invalidate()
        session = null
        catalog = Catalog.Loading
    }

    private fun clearSession(problem: SignInProblem? = null, forgetStored: Boolean = true) {
        discardSession()
        if (forgetStored) forgetSavedSession()
        screenState.value = GamesScreen.SignedOut(problem = problem)
    }

    private fun forgetSavedSession(): Boolean = runCatching { store?.clear() }.isSuccess

    private fun saveSession(signedIn: GamesSession) {
        val target = store ?: return
        val snapshot = signedIn.snapshot() ?: return
        if (runCatching { target.save(snapshot) }.isSuccess || forgetSavedSession()) savedSessionMayDiffer = false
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
        scheduleExpiry(signedIn)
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
                    val status = (e as? GamesHttpException)?.status
                    val retryable = if (status == null) e is IOException else status == 429 || status in 500..599
                    if (retryable && store != null) {
                        // Hide private data, but retry the same still-valid session on the next foreground.
                        catalog = Catalog.Loading
                        screenState.value = GamesScreen.SessionUnavailable
                    } else clearSession(problem)
                }
                return@launch
            }
            currentCoroutineContext().ensureActive()
            if (session !== signedIn || !foreground || expireIfNeeded(signedIn)) return@launch
            signedIn.confirm(info)
            if (expireIfNeeded(signedIn)) return@launch
            saveSession(signedIn)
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
