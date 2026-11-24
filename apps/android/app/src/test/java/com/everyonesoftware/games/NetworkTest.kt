package com.everyonesoftware.games

import kotlinx.coroutines.test.runTest
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.*
import org.junit.Test

class NetworkTest {
    @Test fun validatesBareHttpsServerAndBuildsFixedPath() {
        assertEquals("https://games.example:8443/api/v1/library", libraryUrl(" https://games.example:8443/ ").toString())
        listOf("http://games.example", "https://user@games.example", "https://games.example/other",
            "https://games.example/?token=x", "https://games.example/#x", "https://games.example/../").forEach {
            assertNull(it, libraryUrl(it))
        }
    }

    @Test fun readsRealResponseInOrderAndDistinguishesEmpty() = runTest {
        MockWebServer().use { server ->
            server.enqueue(MockResponse().setBody("""{"games":[{"id":"a","title":"Example A","platform":"snes"},{"id":"b","title":"Example B","platform":"gba"}]}"""))
            server.enqueue(MockResponse().setBody("""{"games":[]}"""))
            val client = GamesNetwork(OkHttpClient())
            val path = server.url("/api/v1/library")
            assertEquals(listOf(Game("a", "Example A", "snes"), Game("b", "Example B", "gba")), client.library(path))
            assertTrue(client.library(path).isEmpty())
            assertEquals("GET /api/v1/library HTTP/1.1", server.takeRequest().requestLine)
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

    @Test fun networkDoesNotFollowRedirectsOrTreatFailuresAsEmpty() = runTest {
        MockWebServer().use { server ->
            server.enqueue(MockResponse().setResponseCode(302).addHeader("Location", server.url("/not-library")))
            val result = runCatching { GamesNetwork().library(server.url("/api/v1/library")) }
            assertTrue(result.isFailure)
            assertEquals(1, server.requestCount)
        }
    }
}
