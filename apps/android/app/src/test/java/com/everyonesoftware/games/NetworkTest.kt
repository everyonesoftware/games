package com.everyonesoftware.games

import java.io.IOException
import java.time.Instant
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.QueueDispatcher
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.mockwebserver.SocketPolicy
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.Assert.*
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class NetworkTest {
    @Test fun freshGateRevalidatesStoredSignInBeforeLoadingLibrary() = runTest {
        HttpsFixture().use { tls ->
            val store = MemorySessionStore()
            val first = GamesAccountGate(tls.network, backgroundScope, store) { }
            val ready = tls.openLibrary(first)
            first.close()
            tls.takeRequest() // login
            tls.takeRequest() // catalog

            tls.server.enqueue(MockResponse().setBody(ACCOUNT_BODY).setBodyDelay(200, TimeUnit.MILLISECONDS))
            tls.server.enqueue(MockResponse().setBody("""{"games":[{"id":"private","title":"Private Fixture","platform":"snes"}]}"""))
            val reopened = GamesAccountGate(tls.network, backgroundScope, store) { }
            reopened.restore()
            assertEquals(GamesScreen.CheckingSession, reopened.screen.value)
            assertFalse(reopened.canShowPrivate())
            val check = tls.takeRequest()
            assertEquals("/api/v1/auth/session", check.path)
            assertEquals(SESSION_ID, check.getHeader("X-Games-Session"))
            assertEquals("games_session=synthetic", check.getHeader("Cookie"))
            assertEquals(ready, reopened.screen.first { it is GamesScreen.SignedIn && it.catalog is Catalog.Ready })
            assertEquals("/api/v1/library?include=nes", tls.takeRequest().path)
            reopened.close()
        }
    }

    @Test fun retryableRestoreFailureKeepsSessionButRevocationForgetsIt() = runTest {
        HttpsFixture().use { tls ->
            val store = MemorySessionStore()
            val first = GamesAccountGate(tls.network, backgroundScope, store) { }
            tls.openLibrary(first)
            first.close()
            val reopened = GamesAccountGate(tls.network, backgroundScope, store) { }
            tls.server.enqueue(MockResponse().setResponseCode(503))
            reopened.restore()
            reopened.screen.first { it == GamesScreen.SessionUnavailable }
            assertFalse(reopened.canShowPrivate())
            assertNotNull(store.load())
            assertEquals(3, tls.server.requestCount)
            tls.server.enqueue(MockResponse().setResponseCode(401))
            reopened.retrySession()
            assertEquals(GamesScreen.SignedOut(problem = SignInProblem.SESSION_ENDED), reopened.screen.first { it is GamesScreen.SignedOut })
            assertNull(store.load())
            GamesAccountGate(tls.network, backgroundScope, store) { }.restore()
            assertEquals(4, tls.server.requestCount)
        }
    }

    @Test fun explicitSignOutForgetsStoredSessionBeforeServerReply() = runTest {
        HttpsFixture().use { tls ->
            val store = MemorySessionStore()
            val first = GamesAccountGate(tls.network, backgroundScope, store) { }
            tls.openLibrary(first)
            tls.takeRequest() // login
            tls.takeRequest() // catalog
            tls.server.enqueue(MockResponse().setResponseCode(503))
            first.signOut()
            assertNull(store.load())
            assertEquals("/api/v1/auth/logout", tls.takeRequest().path)
            first.close()
            val reopened = GamesAccountGate(tls.network, backgroundScope, store) { }
            reopened.restore()
            assertEquals(GamesScreen.SignedOut(), reopened.screen.value)
            assertEquals(3, tls.server.requestCount)
        }
    }

    @Test fun failedLocalAndRemoteSignOutKeepsPrivateWorkspaceLockedUntilRetry() = runTest {
        HttpsFixture().use { tls ->
            val store = MemorySessionStore()
            val gate = GamesAccountGate(tls.network, backgroundScope, store) { }
            tls.openLibrary(gate)
            tls.takeRequest() // login
            tls.takeRequest() // catalog
            store.failClear = true
            tls.server.enqueue(MockResponse().setResponseCode(503))
            gate.signOut()
            assertFalse(gate.canShowPrivate())
            assertFalse("Sign-out must not be presented as complete", gate.screen.value is GamesScreen.SignedOut)
            gate.signOut() // A second press cannot overlap the pending operation.
            val firstAttempt = tls.takeRequest()
            assertEquals("/api/v1/auth/logout", firstAttempt.path)
            gate.screen.first { it == GamesScreen.SignOutUnconfirmed }
            assertNotNull(store.load())
            gate.leaveForeground()
            gate.enterForeground()
            gate.restore()
            gate.retrySession()
            gate.refresh()
            gate.signIn(tls.server.url("/"), "fixture", "synthetic-password")
            runCurrent()
            assertEquals(GamesScreen.SignOutUnconfirmed, gate.screen.value)
            assertFalse(gate.canShowPrivate())
            assertEquals(3, tls.server.requestCount)

            tls.server.enqueue(MockResponse().setResponseCode(204))
            gate.signOut()
            val retry = tls.takeRequest()
            assertEquals(firstAttempt.requestLine, retry.requestLine)
            assertEquals(firstAttempt.getHeader("Cookie"), retry.getHeader("Cookie"))
            assertEquals(SESSION_ID, retry.getHeader("X-Games-Session"))
            gate.screen.first { it == GamesScreen.SignedOut() }
            assertFalse(gate.canShowPrivate())
            assertNotNull(store.load()) // Not removed locally; only remote revocation was confirmed.
            gate.close()

            val reopened = GamesAccountGate(tls.network, backgroundScope, store) { }
            tls.server.enqueue(MockResponse().setResponseCode(401))
            reopened.restore()
            assertEquals("/api/v1/auth/session", tls.takeRequest().path)
            reopened.screen.first { it == GamesScreen.SignedOut(problem = SignInProblem.SESSION_ENDED) }
            assertEquals(5, tls.server.requestCount)
            assertFalse(reopened.canShowPrivate())
        }
    }

    @Test fun retryWithLocalRemovalDoesNotLetLateRevocationFailureChangeNewSession() = runTest {
        HttpsFixture().use { tls ->
            val store = MemorySessionStore()
            val scope = CoroutineScope(backgroundScope.coroutineContext + SupervisorJob(backgroundScope.coroutineContext[Job]))
            val gate = GamesAccountGate(tls.network, scope, store) { }
            val releaseLogout = CountDownLatch(1)
            try {
                tls.openLibrary(gate)
                tls.takeRequest() // login
                tls.takeRequest() // catalog
                store.failClear = true
                tls.server.enqueue(MockResponse().setResponseCode(503))
                gate.signOut()
                assertEquals("/api/v1/auth/logout", tls.takeRequest().path)
                gate.screen.first { it == GamesScreen.SignOutUnconfirmed }

                val replies = QueueDispatcher()
                tls.server.dispatcher = object : Dispatcher() {
                    override fun dispatch(request: RecordedRequest): MockResponse {
                        if (request.path != "/api/v1/auth/logout") return replies.dispatch(request)
                        check(releaseLogout.await(4, TimeUnit.SECONDS))
                        return MockResponse().setResponseCode(503)
                    }
                }
                store.failClear = false
                gate.signOut()
                val oldLogout = scope.coroutineContext[Job]!!.children.single { it.isActive }
                assertEquals("/api/v1/auth/logout", tls.takeRequest().path)
                assertNull(store.load())
                assertEquals(GamesScreen.SignedOut(), gate.screen.value)

                val newId = "A".repeat(43)
                replies.enqueueResponse(MockResponse().addHeader("Set-Cookie", TEST_COOKIE.replace("synthetic", "replacement"))
                    .setBody(ACCOUNT_BODY.replace(SESSION_ID, newId)))
                replies.enqueueResponse(MockResponse().setBody("""{"games":[]}"""))
                gate.signIn(tls.server.url("/"), "fixture", "synthetic-password")
                val current = gate.screen.first { it is GamesScreen.SignedIn && it.catalog is Catalog.Ready }
                assertEquals("/api/v1/auth/login", tls.takeRequest().path)
                assertEquals(newId, tls.takeRequest().getHeader("X-Games-Session"))
                val saved = store.load()
                assertNotNull(saved)

                releaseLogout.countDown()
                oldLogout.join()
                assertEquals(current, gate.screen.value)
                assertTrue(gate.canShowPrivate())
                assertTrue(saved == store.load()) // Don't print the credential if equality fails.
            } finally {
                releaseLogout.countDown()
                gate.close()
                scope.cancel()
            }
        }
    }

    @Test fun revokingReplacementDoesNotConfirmSignOutIfAnOlderSessionMayStillBeStored() = runTest {
        HttpsFixture().use { tls ->
            val store = MemorySessionStore()
            val first = GamesAccountGate(tls.network, backgroundScope, store) { }
            tls.openLibrary(first)
            first.close()
            tls.takeRequest() // login
            tls.takeRequest() // catalog
            val older = store.load()
            assertNotNull(older)

            store.failLoad = true
            store.failSave = true
            store.failClear = true
            val replacement = GamesAccountGate(tls.network, backgroundScope, store) { }
            replacement.restore()
            val newId = "A".repeat(43)
            tls.enqueueLogin(ACCOUNT_BODY.replace(SESSION_ID, newId), TEST_COOKIE.replace("synthetic", "replacement"))
            tls.server.enqueue(MockResponse().setBody("""{"games":[]}"""))
            replacement.signIn(tls.server.url("/"), "fixture", "synthetic-password")
            replacement.screen.first { it is GamesScreen.SignedIn && it.catalog is Catalog.Ready }
            tls.takeRequest() // replacement login
            tls.takeRequest() // replacement catalog

            tls.server.enqueue(MockResponse().setResponseCode(204))
            replacement.signOut()
            assertEquals(newId, tls.takeRequest().getHeader("X-Games-Session"))
            replacement.screen.first { it == GamesScreen.SignOutUnconfirmed }
            assertFalse(replacement.canShowPrivate())
            store.failLoad = false
            assertTrue(older == store.load())

            store.failClear = false
            replacement.signOut()
            assertEquals(GamesScreen.SignedOut(), replacement.screen.value)
            assertNull(store.load())
            assertEquals(5, tls.server.requestCount)
        }
    }

    @Test fun localExpiryClearsAnOpenWorkspaceWithoutAnotherRequest() = runTest {
        val start = Instant.parse(EXPIRY).minusSeconds(5).toEpochMilli()
        var elapsed = 0L
        // The elapsed deadline still wins if the wall clock doesn't advance.
        HttpsFixture(now = { start }, elapsed = { elapsed }).use { tls ->
            val store = MemorySessionStore()
            val gate = GamesAccountGate(tls.network, backgroundScope, store) { }
            tls.openLibrary(gate)
            elapsed = 4_999
            assertTrue(gate.screen.value is GamesScreen.SignedIn)
            elapsed = 5_000
            advanceTimeBy(5_000)
            runCurrent()
            assertEquals(GamesScreen.SignedOut(problem = SignInProblem.SESSION_ENDED), gate.screen.value)
            assertNull(store.load())
            gate.refresh()
            assertEquals(2, tls.server.requestCount)
        }
    }

    @Test fun accountGateHasNoCatalogBeforeSignInOrAfterAProtected401() = runTest {
        HttpsFixture().use { tls ->
            val remembered = mutableListOf<String>()
            val gate = GamesAccountGate(tls.network, backgroundScope) { remembered.add(it.toString()) }
            assertEquals(GamesScreen.SignedOut(), gate.screen.value)
            gate.refresh()
            assertEquals(0, tls.server.requestCount)
            tls.enqueueLogin()
            tls.server.enqueue(MockResponse().setBody("""{"games":[{"id":"private","title":"Private Fixture","platform":"snes"}]}"""))
            gate.signIn(tls.server.url("/"), "fixture", "synthetic-password")
            assertEquals(GamesScreen.SignedOut(pending = true), gate.screen.value)
            val ready = gate.screen.first { it is GamesScreen.SignedIn && it.catalog is Catalog.Ready } as GamesScreen.SignedIn
            assertEquals(Catalog.Ready(listOf(Game("private", "Private Fixture", "snes"))), ready.catalog)
            assertEquals(listOf(tls.server.url("/").toString()), remembered)
            tls.server.enqueue(MockResponse().setResponseCode(401))
            gate.refresh()
            assertEquals(GamesScreen.SignedOut(problem = SignInProblem.SESSION_ENDED), gate.screen.first { it is GamesScreen.SignedOut })
            gate.refresh()
            assertEquals(3, tls.server.requestCount)
        }
    }

    @Test fun foregroundRequiresBoundSessionReadBeforeRevealingRetainedCatalog() = runTest {
        HttpsFixture().use { tls ->
            val gate = GamesAccountGate(tls.network, backgroundScope) { }
            val retained = tls.openLibrary(gate)
            gate.leaveForeground()
            assertFalse("background", gate.screen.value is GamesScreen.SignedIn)
            tls.server.enqueue(MockResponse().setBody(ACCOUNT_BODY).setBodyDelay(300, TimeUnit.MILLISECONDS))
            gate.enterForeground()
            assertFalse("foreground before validation", gate.screen.value is GamesScreen.SignedIn)
            val restored = gate.screen.first { it is GamesScreen.SignedIn }
            assertEquals(retained, restored)
            tls.takeRequest() // login
            tls.takeRequest() // catalog
            val validation = tls.takeRequest()
            assertEquals("GET /api/v1/auth/session HTTP/1.1", validation.requestLine)
            assertEquals(SESSION_ID, validation.getHeader("X-Games-Session"))
            assertEquals("games_session=synthetic", validation.getHeader("Cookie"))
            assertEquals(3, tls.server.requestCount)
        }
    }

    @Test fun foregroundReadbackRejectsRevokedDifferentOrUnverifiableSessions() = runTest {
        for (reply in listOf(
            MockResponse().setResponseCode(401),
            MockResponse().setBody(ACCOUNT_BODY.replace(SESSION_ID, "A".repeat(43))),
            MockResponse().setBody(ACCOUNT_BODY.replace("fixture", "another")),
            MockResponse().setBody("{}"),
            MockResponse().setResponseCode(503),
        )) HttpsFixture().use { tls ->
            val gate = GamesAccountGate(tls.network, backgroundScope) { }
            tls.openLibrary(gate)
            gate.leaveForeground()
            tls.server.enqueue(reply)
            gate.enterForeground()
            assertFalse(gate.screen.value is GamesScreen.SignedIn)
            gate.screen.first { it is GamesScreen.SignedOut }
            gate.refresh()
            assertEquals(3, tls.server.requestCount)
        }
    }

    @Test fun canceledForegroundCheckCannotAuthorizeALaterForeground() = runTest {
        HttpsFixture().use { tls ->
            val gate = GamesAccountGate(tls.network, backgroundScope) { }
            tls.openLibrary(gate)
            tls.takeRequest() // login
            tls.takeRequest() // catalog
            gate.leaveForeground()
            tls.server.enqueue(MockResponse().setBody(ACCOUNT_BODY).setBodyDelay(300, TimeUnit.MILLISECONDS))
            gate.enterForeground()
            assertFalse(gate.screen.value is GamesScreen.SignedIn)
            assertEquals("/api/v1/auth/session", tls.takeRequest().path)
            gate.leaveForeground()
            tls.server.enqueue(MockResponse().setResponseCode(401).setHeadersDelay(500, TimeUnit.MILLISECONDS))
            gate.enterForeground()
            assertEquals("/api/v1/auth/session", tls.takeRequest().path)
            val firstResult = gate.screen.first { it is GamesScreen.SignedIn || it is GamesScreen.SignedOut }
            assertEquals(GamesScreen.SignedOut(problem = SignInProblem.SESSION_ENDED), firstResult)
        }
    }

    @Test fun sessionExpiresWhileForegroundCheckIsInFlight() = runTest {
        val start = Instant.parse(EXPIRY).minusSeconds(5).toEpochMilli()
        var now = start
        HttpsFixture(now = { now }).use { tls ->
            val gate = GamesAccountGate(tls.network, backgroundScope) { }
            tls.openLibrary(gate)
            tls.takeRequest() // login
            tls.takeRequest() // catalog
            gate.leaveForeground()
            tls.server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
            gate.enterForeground()
            assertEquals("/api/v1/auth/session", tls.takeRequest().path)
            now = Instant.parse(EXPIRY).toEpochMilli()
            advanceTimeBy(5_000)
            runCurrent()
            assertEquals(GamesScreen.SignedOut(problem = SignInProblem.SESSION_ENDED), gate.screen.value)
            gate.leaveForeground()
            gate.enterForeground()
            assertEquals(3, tls.server.requestCount)
        }
    }

    @Test fun interruptedInitialCatalogRestartsOnlyAfterForegroundValidation() = runTest {
        HttpsFixture().use { tls ->
            val gate = GamesAccountGate(tls.network, backgroundScope) { }
            tls.enqueueLogin()
            tls.server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
            gate.signIn(tls.server.url("/"), "fixture", "synthetic-password")
            tls.takeRequest() // login
            assertEquals("/api/v1/library?include=nes", tls.takeRequest().path)
            gate.leaveForeground()
            tls.server.enqueue(MockResponse().setBody(ACCOUNT_BODY))
            tls.server.enqueue(MockResponse().setBody("""{"games":[]}"""))
            gate.enterForeground()
            assertEquals("/api/v1/auth/session", tls.takeRequest().path)
            assertEquals("/api/v1/library?include=nes", tls.takeRequest().path)
            assertEquals(GamesScreen.SignedIn(Account("fixture", false, true), Catalog.Ready(emptyList())),
                gate.screen.first { it is GamesScreen.SignedIn && it.catalog is Catalog.Ready })
        }
    }

    @Test fun signOutDiscardsAnInFlightCatalogAndSendsRevocation() = runTest {
        HttpsFixture().use { tls ->
            val gate = GamesAccountGate(tls.network, backgroundScope) { }
            tls.enqueueLogin()
            tls.server.enqueue(MockResponse().setBody("""{"games":[]}"""))
            gate.signIn(tls.server.url("/"), "fixture", "synthetic-password")
            gate.screen.first { it is GamesScreen.SignedIn && it.catalog is Catalog.Ready }
            withContext(Dispatchers.IO) {
                assertNotNull(tls.server.takeRequest(3, TimeUnit.SECONDS)) // login
                assertNotNull(tls.server.takeRequest(3, TimeUnit.SECONDS)) // initial catalog
            }
            tls.server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
            tls.server.enqueue(MockResponse().setResponseCode(204))
            gate.refresh()
            val held = withContext(Dispatchers.IO) { tls.server.takeRequest(3, TimeUnit.SECONDS)!! }
            assertEquals("/api/v1/library?include=nes", held.path)
            gate.signOut()
            assertEquals(GamesScreen.SignedOut(), gate.screen.value)
            val revocation = withContext(Dispatchers.IO) { tls.server.takeRequest(3, TimeUnit.SECONDS)!! }
            assertEquals("/api/v1/auth/logout", revocation.path)
            assertEquals("games_session=synthetic", revocation.getHeader("Cookie"))
            gate.refresh()
            assertEquals(GamesScreen.SignedOut(), gate.screen.value)
            assertEquals(4, tls.server.requestCount)
        }
    }

    @Test fun loginPostsJsonAndRequiresTheServerSession() = runTest {
        HttpsFixture().use { tls ->
            val session = tls.login(password = "synthetic \"password\"")
            assertEquals(Account("fixture", false, true), session.account)
            val request = tls.server.takeRequest(3, TimeUnit.SECONDS)!!
            assertEquals("POST /api/v1/auth/login HTTP/1.1", request.requestLine)
            assertEquals("1", request.getHeader("X-Games-Request"))
            assertTrue(request.getHeader("Content-Type")!!.startsWith("application/json"))
            assertNull(request.getHeader("Cookie"))
            assertNull(request.getHeader("X-Games-Session"))
            assertEquals(Json.parseToJsonElement("""{"username":"fixture","password":"synthetic \"password\""}"""),
                Json.parseToJsonElement(request.body.readUtf8()))
        }
    }

    @Test fun rejectsMissingWrongScopeInsecureOrExpiredSessionCookie() = runTest {
        HttpsFixture().use { tls ->
            listOf(null, "other=synthetic; Path=/api/v1; HttpOnly; Secure",
                "$TEST_COOKIE; Domain=localhost", "games_session=synthetic; Path=/; HttpOnly; Secure",
                "games_session=synthetic; Path=/api/v1; HttpOnly", "$TEST_COOKIE; Max-Age=0").forEach { cookie ->
                tls.server.enqueue(MockResponse().setBody(ACCOUNT_BODY).apply {
                    if (cookie != null) addHeader("Set-Cookie", cookie)
                })
                assertTrue(runCatching { tls.network.login(tls.server.url("/"), "fixture", "synthetic-password") }.isFailure)
            }
        }
    }

    @Test fun rejectsMissingMalformedOrExpiredSessionMetadata() = runTest {
        HttpsFixture().use { tls ->
            for (body in listOf(
                """{"username":"fixture","admin":false,"canUpload":true}""",
                ACCOUNT_BODY.replace(SESSION_ID, "short"),
                ACCOUNT_BODY.replace(SESSION_ID, "!".repeat(43)),
                ACCOUNT_BODY.replace(EXPIRY, "not-a-date"),
                ACCOUNT_BODY.replace(EXPIRY, "2099-01-01T00:00:00+01:00"),
                ACCOUNT_BODY.replace(EXPIRY, "2000-01-01T00:00:00Z"),
            )) {
                tls.enqueueLogin(body)
                assertTrue(body, runCatching { tls.network.login(tls.server.url("/"), "fixture", "synthetic-password") }.isFailure)
            }
        }
    }

    @Test fun preservesLoginRejectionAndThrottleStatus() = runTest {
        HttpsFixture().use { tls ->
            for (status in listOf(401, 429)) {
                tls.server.enqueue(MockResponse().setResponseCode(status).addHeader("Set-Cookie", TEST_COOKIE))
                val failure = runCatching { tls.network.login(tls.server.url("/"), "fixture", "synthetic-password") }.exceptionOrNull()
                assertEquals(status, (failure as GamesHttpException).status)
            }
        }
    }

    @Test fun validatesBareHttpsOrigin() {
        assertEquals("https://games.example:8443/", serverOrigin(" https://games.example:8443/ ").toString())
        listOf("http://games.example", "http://localhost", "https://user@games.example", "https://games.example/other",
            "https://games.example/?token=x", "https://games.example/#x", "https://games.example/../").forEach {
            assertNull(it, serverOrigin(it))
        }
    }

    @Test fun readsAuthorizedCatalogInOrderAndDistinguishesEmptyFromFailure() = runTest {
        HttpsFixture().use { tls ->
            val session = tls.login()
            tls.server.enqueue(MockResponse().setBody("""{"games":[{"id":"a","title":"Example A","platform":"snes"},{"id":"b","title":"Example B","platform":"gba"},{"id":"c","title":"Example C","platform":"nes"}]}"""))
            tls.server.enqueue(MockResponse().setResponseCode(503))
            tls.server.enqueue(MockResponse().setBody("""{"games":[]}"""))
            val games = tls.network.library(session)
            assertEquals(listOf(Game("a", "Example A", "snes"), Game("b", "Example B", "gba"), Game("c", "Example C", "nes")), games)
            assertEquals("NES", games.last().platformName)
            val failure = runCatching { tls.network.library(session) }.exceptionOrNull()
            assertEquals(503, (failure as GamesHttpException).status)
            assertTrue(tls.network.library(session).isEmpty())
            tls.server.takeRequest(3, TimeUnit.SECONDS)!! // login
            val library = tls.server.takeRequest(3, TimeUnit.SECONDS)!!
            assertEquals("GET /api/v1/library?include=nes HTTP/1.1", library.requestLine)
            assertEquals("games_session=synthetic", library.getHeader("Cookie"))
            assertEquals(SESSION_ID, library.getHeader("X-Games-Session"))
        }
    }

    @Test fun unauthorizedCatalogInvalidatesTheInMemorySession() = runTest {
        HttpsFixture().use { tls ->
            val session = tls.login()
            tls.server.enqueue(MockResponse().setResponseCode(401))
            repeat(2) {
                val failure = runCatching { tls.network.library(session) }.exceptionOrNull()
                assertEquals(401, (failure as GamesHttpException).status)
            }
            assertEquals(2, tls.server.requestCount)
        }
    }

    @Test fun logsOutWithTheSessionAndDiscardsItEvenIfRevocationFails() = runTest {
        for (status in listOf(204, 200, 401, 503)) HttpsFixture().use { tls ->
            val session = tls.login()
            tls.server.enqueue(MockResponse().setResponseCode(status))
            assertEquals(status == 204, runCatching { tls.network.prepareLogout(session)() }.isSuccess)
            tls.server.takeRequest(3, TimeUnit.SECONDS)!! // login
            val logout = tls.server.takeRequest(3, TimeUnit.SECONDS)!!
            assertEquals("POST /api/v1/auth/logout HTTP/1.1", logout.requestLine)
            assertEquals("1", logout.getHeader("X-Games-Request"))
            assertEquals("games_session=synthetic", logout.getHeader("Cookie"))
            assertEquals(SESSION_ID, logout.getHeader("X-Games-Session"))
            assertTrue(runCatching { tls.network.library(session) }.isFailure)
            assertEquals(2, tls.server.requestCount)
        }
    }

    @Test fun loginAndAuthorizedCatalogNeverFollowRedirects() = runTest {
        HttpsFixture().use { tls ->
            HttpsFixture().use { other ->
                val session = tls.login()
                // Same host but another port is another origin. Nothing may reach it.
                repeat(2) {
                    tls.server.enqueue(MockResponse().setResponseCode(307).addHeader("Location", other.server.url("/api/v1/elsewhere")))
                    other.server.enqueue(MockResponse().setBody("{}"))
                }
                assertEquals(307, (runCatching { tls.network.login(tls.server.url("/"), "fixture", "synthetic-password") }
                    .exceptionOrNull() as GamesHttpException).status)
                assertEquals(307, (runCatching { tls.network.library(session) }.exceptionOrNull() as GamesHttpException).status)
                assertEquals(3, tls.server.requestCount)
                assertEquals(0, other.server.requestCount)
            }
        }
    }

    @Test fun updateDiscoveryNeverUsesGameCookiesEvenOnTheSameOriginAndPathScope() = runTest {
        HttpsFixture().use { tls ->
            tls.login()
            tls.server.enqueue(MockResponse().setBody("""{"schema":1,"packageId":"com.everyonesoftware.games","versionCode":2,"versionName":"0.1.2"}"""))
            val status = tls.network.update(tls.server.url("/api/v1/release"), "com.everyonesoftware.games", 1)
            assertEquals(UpdateStatus.Available("0.1.2"), status)
            tls.server.takeRequest(3, TimeUnit.SECONDS)!! // login
            val feed = tls.server.takeRequest(3, TimeUnit.SECONDS)!!
            assertNull(feed.getHeader("Cookie"))
            assertNull(feed.getHeader("X-Games-Session"))
            assertNull(feed.getHeader("X-Games-Request"))
            assertNull(feed.getHeader("Authorization"))
        }
    }

    @Test fun rejectsInvalidDuplicateAndOversizeCatalogs() {
        assertThrows(IllegalArgumentException::class.java) { parseLibrary("{}") }
        assertThrows(IllegalArgumentException::class.java) { parseLibrary("""{"games":[{"id":"a","title":"One","platform":"snes"},{"id":"a","title":"Two","platform":"psx"}]}""") }
        assertThrows(IllegalArgumentException::class.java) { parseLibrary("""{"games":[{"id":1,"title":"One","platform":"snes"}]}""") }
        assertThrows(IllegalArgumentException::class.java) { parseLibrary("""{"games":[{"id":"a","title":"One","platform":"unknown"}]}""") }
        assertThrows(IllegalArgumentException::class.java) { parseLibrary(" ".repeat(1_048_577)) }
    }

    @Test fun discoveryRejectsWrongPackageAndOnlyOffersHigherCode() {
        val raw = """{"schema":1,"packageId":"com.everyonesoftware.games.tv","versionCode":2,"versionName":"0.1.1"}"""
        assertEquals(UpdateStatus.Available("0.1.1"), parseUpdate(raw, "com.everyonesoftware.games.tv", 1))
        assertEquals(UpdateStatus.Current, parseUpdate(raw, "com.everyonesoftware.games.tv", 2))
        assertThrows(IllegalArgumentException::class.java) { parseUpdate(raw, "com.everyonesoftware.games", 1) }
    }

    private class MemorySessionStore : GamesSessionStore {
        private var value: String? = null
        var failLoad = false
        var failSave = false
        var failClear = false
        override fun load(): String? {
            if (failLoad) throw IOException("Injected load failure")
            return value
        }
        override fun save(value: String) {
            if (failSave) throw IOException("Injected save failure")
            this.value = value
        }
        override fun clear() {
            if (failClear) throw IOException("Injected clear failure")
            value = null
        }
    }

    private class HttpsFixture(
        now: () -> Long = System::currentTimeMillis,
        elapsed: () -> Long = { TimeUnit.NANOSECONDS.toMillis(System.nanoTime()) },
    ) : AutoCloseable {
        private val cert = HeldCertificate.Builder().addSubjectAlternativeName("localhost").build()
        private val listener = HandshakeCertificates.Builder().heldCertificate(cert).build()
        private val trusted = HandshakeCertificates.Builder().addTrustedCertificate(cert.certificate).build()
        val server = MockWebServer().apply { useHttps(listener.sslSocketFactory(), false) }
        val network = GamesNetwork(OkHttpClient.Builder().sslSocketFactory(trusted.sslSocketFactory(), trusted.trustManager)
            .callTimeout(5, TimeUnit.SECONDS).build(), now, elapsed)

        suspend fun takeRequest() = withContext(Dispatchers.IO) { requireNotNull(server.takeRequest(3, TimeUnit.SECONDS)) }

        suspend fun openLibrary(gate: GamesAccountGate): GamesScreen.SignedIn {
            enqueueLogin()
            server.enqueue(MockResponse().setBody("""{"games":[{"id":"private","title":"Private Fixture","platform":"snes"}]}"""))
            gate.signIn(server.url("/"), "fixture", "synthetic-password")
            return gate.screen.first { it is GamesScreen.SignedIn && it.catalog is Catalog.Ready } as GamesScreen.SignedIn
        }

        suspend fun login(password: String = "synthetic-password"): GamesSession {
            enqueueLogin()
            return network.login(server.url("/"), "fixture", password)
        }

        fun enqueueLogin(body: String = ACCOUNT_BODY, cookie: String = TEST_COOKIE) {
            server.enqueue(MockResponse().addHeader("Set-Cookie", cookie).setBody(body))
        }

        override fun close() = server.close()
    }

    private companion object {
        const val TEST_COOKIE = "games_session=synthetic; Path=/api/v1; Secure; HttpOnly; SameSite=Strict"
        const val SESSION_ID = "abcdefghijklmnopqrstuvwxyz0123456789abcdefg"
        const val EXPIRY = "2099-01-01T00:00:00Z"
        const val ACCOUNT_BODY = """{"username":"fixture","admin":false,"canUpload":true,"sessionId":"$SESSION_ID","expiresAt":"$EXPIRY"}"""
    }
}
