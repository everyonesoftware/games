package com.everyonesoftware.games

import java.io.IOException
import java.net.URI
import java.time.Instant
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.*
import okhttp3.Call
import okhttp3.Callback
import okhttp3.Cookie
import okhttp3.CookieJar
import okhttp3.Headers
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

private const val CATALOG_LIMIT = 1_048_576L
private const val UPDATE_LIMIT = 16_384L
private const val ACCOUNT_LIMIT = 16_384L
private const val SESSION_COOKIE = "games_session"
private const val SESSION_BINDING = "X-Games-Session"
private val sessionIdPattern = Regex("[A-Za-z0-9_-]{43}")
private val accountNamePattern = Regex("[a-z0-9_-]{3,64}")
private val utcExpiryPattern = Regex("[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\\.[0-9]{1,9})?(?:Z|\\+00:00)")
private val jsonMediaType = "application/json".toMediaType()
private val platforms = mapOf("nes" to "NES", "snes" to "Super Nintendo", "psx" to "PlayStation", "gba" to "Game Boy Advance")

data class Game(val id: String, val title: String, val platform: String) {
    val platformName get() = platforms.getValue(platform)
}

data class Account(val username: String, val admin: Boolean, val canUpload: Boolean)

internal class GamesHttpException(val status: Int) : IOException("Request failed ($status)")

internal class SessionInfo(val account: Account, val id: String, val expiresAtMillis: Long)

internal class GamesSession(
    info: SessionInfo,
    private val origin: HttpUrl,
    cookie: Cookie,
    private val now: () -> Long,
    private val elapsed: () -> Long,
) {
    // A session can construct requests only relative to its own scheme, host, and port.
    private val token = AtomicReference<Cookie?>(cookie)
    private val id = info.id
    private var expiresAt = minOf(info.expiresAtMillis, cookie.expiresAt)
    private var elapsedDeadline = elapsed() + (expiresAt - now()).coerceAtLeast(0)
    var account = info.account
        private set

    fun remainingMillis(): Long = minOf(expiresAt - now(), elapsedDeadline - elapsed()).coerceAtLeast(0)

    fun matches(info: SessionInfo): Boolean = id == info.id && account.username == info.account.username

    fun confirm(info: SessionInfo) {
        check(matches(info))
        // A session has a fixed lifetime. Readback may shorten it, never extend it.
        expiresAt = minOf(expiresAt, info.expiresAtMillis)
        elapsedDeadline = minOf(elapsedDeadline, elapsed() + (expiresAt - now()).coerceAtLeast(0))
        account = info.account
    }

    fun request(path: String, consume: Boolean = false, query: Pair<String, String>? = null): Request.Builder {
        val cookie = (if (consume) token.getAndSet(null) else token.get())
            ?: throw GamesHttpException(401)
        val url = origin.newBuilder().encodedPath(path).apply {
            query?.let { (name, value) -> addQueryParameter(name, value) }
        }.build()
        if (remainingMillis() == 0L || !cookie.matches(url)) {
            invalidate()
            throw GamesHttpException(401)
        }
        return Request.Builder().url(url).header("Cookie", "$SESSION_COOKIE=${cookie.value}")
            .header(SESSION_BINDING, id)
    }

    fun invalidate() { token.set(null) }

    fun snapshot(): String? = token.get()?.let { cookie ->
        buildJsonObject {
            put("origin", origin.toString())
            put("cookie", cookie.toString())
            put("username", account.username)
            put("sessionId", id)
            put("expiresAtMillis", expiresAt)
        }.toString()
    }
}

sealed interface UpdateStatus {
    data object Unavailable : UpdateStatus
    data object Checking : UpdateStatus
    data object Current : UpdateStatus
    data object Failed : UpdateStatus
    data class Available(val version: String) : UpdateStatus
}

internal fun serverOrigin(value: String): HttpUrl? {
    val text = value.trim()
    if (text.length > 512) return null
    val uri = runCatching { URI(text) }.getOrNull() ?: return null
    if (!uri.scheme.equals("https", ignoreCase = true) || uri.host == null ||
        uri.rawUserInfo != null || uri.rawQuery != null || uri.rawFragment != null ||
        uri.rawPath !in listOf("", "/")) return null
    return text.toHttpUrlOrNull()
}

private fun JsonObject.text(key: String): String {
    val value = get(key) as? JsonPrimitive
    require(value != null && value.isString)
    return value.content
}

fun parseLibrary(raw: String): List<Game> {
    require(raw.toByteArray(Charsets.UTF_8).size <= CATALOG_LIMIT)
    val records = Json.parseToJsonElement(raw).jsonObject["games"] as? JsonArray
    require(records != null && records.size <= 2_000)
    val seen = mutableSetOf<String>()
    return records.map { item ->
        val row = item.jsonObject
        val id = row.text("id")
        val title = row.text("title")
        val platform = row.text("platform")
        require(id.isNotBlank() && id.length <= 128 && id.none(Char::isISOControl) && seen.add(id))
        require(title.isNotBlank() && title.length <= 240 && title.none(Char::isISOControl) && platform in platforms)
        Game(id, title, platform)
    }
}

fun parseUpdate(raw: String, packageId: String, installed: Int): UpdateStatus {
    require(raw.toByteArray(Charsets.UTF_8).size <= UPDATE_LIMIT)
    val item = Json.parseToJsonElement(raw).jsonObject
    require(item["schema"] == JsonPrimitive(1) && item.text("packageId") == packageId)
    val code = (item["versionCode"] as? JsonPrimitive)?.takeUnless { it.isString }?.intOrNull
    val name = item.text("versionName")
    require(code != null && code in 1..2_100_000_000 && name.matches(Regex("[0-9]{1,9}\\.[0-9]{1,9}\\.[0-9]{1,9}")))
    return if (code > installed) UpdateStatus.Available(name) else UpdateStatus.Current
}

internal class GamesNetwork(
    client: OkHttpClient = OkHttpClient.Builder().callTimeout(8, TimeUnit.SECONDS).build(),
    private val now: () -> Long = System::currentTimeMillis,
    private val elapsed: () -> Long = { TimeUnit.NANOSECONDS.toMillis(System.nanoTime()) },
) {
    private val client = client.newBuilder()
        .followRedirects(false).followSslRedirects(false).retryOnConnectionFailure(false)
        .cookieJar(CookieJar.NO_COOKIES).cache(null).build()

    suspend fun login(origin: HttpUrl, username: String, password: String): GamesSession {
        require(serverOrigin(origin.toString()) == origin)
        val url = origin.newBuilder().encodedPath("/api/v1/auth/login").build()
        val body = buildJsonObject { put("username", username); put("password", password) }
        val reply = read(Request.Builder().url(url).gamesPost(body.toString()), ACCOUNT_LIMIT)
        val info = sessionInfo(reply.body)
        val cookie = Cookie.parseAll(url, reply.headers).filter { it.name == SESSION_COOKIE }.singleOrNull()
        if (!validCookie(cookie, url)) {
            throw IOException("Missing or invalid Games session")
        }
        return GamesSession(info, origin, requireNotNull(cookie), now, elapsed)
    }

    fun restore(raw: String): GamesSession {
        val item = Json.parseToJsonElement(raw).jsonObject
        val origin = requireNotNull(serverOrigin(item.text("origin")))
        val url = origin.newBuilder().encodedPath("/api/v1/auth/session").build()
        val username = item.text("username")
        val id = item.text("sessionId")
        val expiry = item.getValue("expiresAtMillis").jsonPrimitive.long
        val cookie = Cookie.parse(url, item.text("cookie"))
        require(username.matches(accountNamePattern) && id.matches(sessionIdPattern) && expiry in 1..253402300799999L)
        require(validCookie(cookie, url))
        // Roles come only from the server's current session read, never from disk.
        return GamesSession(SessionInfo(Account(username, false, false), id, expiry), origin, requireNotNull(cookie), now, elapsed)
    }

    private fun validCookie(cookie: Cookie?, url: HttpUrl): Boolean =
        cookie != null && cookie.name == SESSION_COOKIE && cookie.hostOnly && cookie.secure && cookie.httpOnly &&
            cookie.path == "/api/v1" && cookie.value.isNotEmpty() && cookie.expiresAt > now() && cookie.matches(url)

    private fun sessionInfo(raw: String): SessionInfo {
        val item = Json.parseToJsonElement(raw).jsonObject
        val name = item.text("username")
        val id = item.text("sessionId")
        val expiry = item.text("expiresAt")
        require(name.matches(accountNamePattern) && id.matches(sessionIdPattern) && expiry.matches(utcExpiryPattern))
        val expiresAt = Instant.parse(expiry).toEpochMilli()
        require(expiresAt > now())
        return SessionInfo(Account(name, item.boolean("admin"), item.boolean("canUpload")), id, expiresAt)
    }

    suspend fun revalidate(session: GamesSession): SessionInfo {
        val info = sessionInfo(read(session.request("/api/v1/auth/session"), ACCOUNT_LIMIT).body)
        if (!session.matches(info)) throw GamesHttpException(401)
        return info
    }

    suspend fun library(session: GamesSession): List<Game> = try {
        val body = read(session.request("/api/v1/library", query = "include" to "nes"), CATALOG_LIMIT).body
        withContext(Dispatchers.Default) { parseLibrary(body) }
    } catch (e: GamesHttpException) {
        if (e.status == 401) session.invalidate()
        throw e
    }

    fun prepareLogout(session: GamesSession): suspend () -> Unit {
        // Consume the live token once; only this exact, bound logout request can be retried.
        val request = session.request("/api/v1/auth/logout", consume = true).gamesPost("").build()
        return {
            if (session.remainingMillis() == 0L) throw IOException("Session expired")
            read(request.newBuilder(), 0, expectedStatus = 204)
        }
    }

    suspend fun update(url: HttpUrl, packageId: String, installed: Int) =
        parseUpdate(read(Request.Builder().url(url), UPDATE_LIMIT).body, packageId, installed)

    private fun JsonObject.boolean(key: String): Boolean {
        val value = get(key) as? JsonPrimitive
        require(value != null && !value.isString)
        return requireNotNull(value.booleanOrNull)
    }

    private fun Request.Builder.gamesPost(body: String) =
        header("X-Games-Request", "1").post(body.toRequestBody(jsonMediaType))

    private class Reply(val body: String, val headers: Headers)

    private suspend fun read(
        request: Request.Builder,
        limit: Long,
        expectedStatus: Int? = null,
    ): Reply = suspendCancellableCoroutine { continuation ->
        val call = client.newCall(request.header("Accept", "application/json").build())
        continuation.invokeOnCancellation { call.cancel() }
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) { continuation.resumeWithException(e) }
            override fun onResponse(call: Call, response: Response) {
                val result = runCatching {
                    response.use {
                        if (!it.isSuccessful || (expectedStatus != null && it.code != expectedStatus)) {
                            throw GamesHttpException(it.code)
                        }
                        val body = it.body ?: throw IOException("Missing response")
                        val source = body.source()
                        if (body.contentLength() > limit || source.request(limit + 1)) throw IOException("Response too large")
                        Reply(source.readUtf8(), it.headers)
                    }
                }
                continuation.resumeWith(result)
            }
        })
    }
}
