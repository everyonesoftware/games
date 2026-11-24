package com.everyonesoftware.games

import java.io.IOException
import java.net.URI
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.json.*
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

private const val CATALOG_LIMIT = 1_048_576L
private const val UPDATE_LIMIT = 16_384L
private val platforms = mapOf("snes" to "Super Nintendo", "psx" to "PlayStation", "gba" to "Game Boy Advance")

data class Game(val id: String, val title: String, val platform: String) {
    val platformName get() = platforms.getValue(platform)
}

sealed interface UpdateStatus {
    data object Unavailable : UpdateStatus
    data object Checking : UpdateStatus
    data object Current : UpdateStatus
    data object Failed : UpdateStatus
    data class Available(val version: String) : UpdateStatus
}

fun libraryUrl(value: String): HttpUrl? {
    val text = value.trim()
    if (text.length > 512) return null
    val uri = runCatching { URI(text) }.getOrNull() ?: return null
    if (!uri.scheme.equals("https", ignoreCase = true) || uri.host == null ||
        uri.rawUserInfo != null || uri.rawQuery != null || uri.rawFragment != null ||
        uri.rawPath !in listOf("", "/")) return null
    return text.toHttpUrlOrNull()?.newBuilder()?.encodedPath("/api/v1/library")?.build()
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

class GamesNetwork(private val client: OkHttpClient = OkHttpClient.Builder()
    .followRedirects(false).followSslRedirects(false).callTimeout(8, TimeUnit.SECONDS).build()) {
    suspend fun library(url: HttpUrl) = parseLibrary(read(url, CATALOG_LIMIT))
    suspend fun update(url: HttpUrl, packageId: String, installed: Int) =
        parseUpdate(read(url, UPDATE_LIMIT), packageId, installed)

    private suspend fun read(url: HttpUrl, limit: Long): String = suspendCancellableCoroutine { continuation ->
        val call = client.newCall(Request.Builder().url(url).header("Accept", "application/json").build())
        continuation.invokeOnCancellation { call.cancel() }
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) { continuation.resumeWithException(e) }
            override fun onResponse(call: Call, response: Response) {
                val result = runCatching {
                    response.use {
                        if (!it.isSuccessful) throw IOException("Request failed")
                        val body = it.body ?: throw IOException("Missing response")
                        val source = body.source()
                        if (body.contentLength() > limit || source.request(limit + 1)) throw IOException("Response too large")
                        source.readUtf8()
                    }
                }
                continuation.resumeWith(result)
            }
        })
    }
}
