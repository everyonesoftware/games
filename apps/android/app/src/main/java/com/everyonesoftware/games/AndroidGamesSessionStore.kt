package com.everyonesoftware.games

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

internal class AndroidGamesSessionStore(context: Context) : GamesSessionStore {
    private val preferences = context.getSharedPreferences("games_session", Context.MODE_PRIVATE)
    private val alias = "games-session-v1"

    private fun keyStore() = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
    private fun Cipher.bind() = updateAAD(alias.toByteArray())

    override fun save(value: String) {
        val key = keyStore().getKey(alias, null) as? SecretKey ?: KeyGenerator.getInstance(
            KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore",
        ).apply {
            init(KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build())
        }.generateKey()
        val cipher = Cipher.getInstance("AES/GCM/NoPadding").apply {
            init(Cipher.ENCRYPT_MODE, key)
            bind()
        }
        val sealed = cipher.iv + cipher.doFinal(value.toByteArray())
        check(preferences.edit().putString("sealed", Base64.encodeToString(sealed, Base64.NO_WRAP)).commit())
    }

    override fun load(): String? {
        val encoded = preferences.getString("sealed", null) ?: return null
        require(encoded.length <= 32_768)
        val sealed = Base64.decode(encoded, Base64.NO_WRAP)
        require(sealed.size > 12 + 16)
        val key = requireNotNull(keyStore().getKey(alias, null))
        val cipher = Cipher.getInstance("AES/GCM/NoPadding").apply {
            init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(128, sealed, 0, 12))
            bind()
        }
        return cipher.doFinal(sealed, 12, sealed.size - 12).toString(Charsets.UTF_8)
    }

    override fun clear() {
        if (!preferences.edit().remove("sealed").commit()) {
            // If the file cannot be overwritten, make the old ciphertext unusable.
            keyStore().deleteEntry(alias)
        }
    }
}
