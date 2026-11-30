package com.everyonesoftware.games

import android.app.Instrumentation
import android.content.ComponentName
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.drawable.Drawable
import android.os.SystemClock
import android.view.InputDevice
import android.view.KeyCharacterMap
import android.view.KeyEvent
import android.view.MotionEvent
import android.view.View
import android.widget.Button
import android.widget.EditText
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class LauncherTest {
    @Test fun savedSessionIsSealedAndReadableByANewStore() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val store = AndroidGamesSessionStore(context)
        val fixture = "synthetic session fixture, not account credentials"
        val preferences = context.getSharedPreferences("games_session", 0)
        try {
            store.save(fixture)
            val sealed = preferences.getString("sealed", null)!!
            assertFalse(sealed.contains(fixture))
            assertEquals(fixture, AndroidGamesSessionStore(context).load())
            store.save(fixture)
            assertNotEquals(sealed, preferences.getString("sealed", null))
            store.clear()
            assertNull(AndroidGamesSessionStore(context).load())
        } finally {
            store.clear()
        }
    }

    @Test fun freshLaunchShowsOnlySignIn() {
        val instrument = InstrumentationRegistry.getInstrumentation()
        val target = instrument.targetContext
        val launcher = Intent(target, MainActivity::class.java)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TASK)
        val activity = instrument.startActivitySync(launcher) as MainActivity
        try {
            instrument.waitForIdleSync()
            assertNull(activity.window.decorView.findViewWithTag<View>("settings"))
            assertNull(activity.window.decorView.findViewWithTag<View>("catalog"))
            assertNotNull(activity.window.decorView.findViewWithTag<View>("server-address"))
            assertNotNull(activity.window.decorView.findViewWithTag<View>("username"))
            assertNotNull(activity.window.decorView.findViewWithTag<View>("password"))
            assertNotNull(activity.window.decorView.findViewWithTag<View>("sign-in"))
        } finally {
            instrument.runOnMainSync { activity.finish() }
        }
    }

    @Test fun launcherUsesGamepadArtwork() {
        val target = InstrumentationRegistry.getInstrumentation().targetContext
        val gamesIcon = target.getDrawable(target.applicationInfo.icon)!!.renderAt(128, 128)
        val gold = Color.rgb(0xF1, 0xC3, 0x8A)
        val brown = Color.rgb(0x39, 0x27, 0x1E)
        assertEquals("rounded icon corner", Color.TRANSPARENT, gamesIcon.getPixel(0, 0))
        assertEquals("gold icon tile", gold, gamesIcon.getPixel(64, 20))
        assertEquals("gamepad body", brown, gamesIcon.getPixel(64, 60))
        assertEquals("D-pad", gold, gamesIcon.getPixel(41, 60))
        assertEquals("first button", gold, gamesIcon.getPixel(86, 53))
        assertEquals("second button", gold, gamesIcon.getPixel(96, 64))

        if (BuildConfig.TV) {
            val banner = target.getDrawable(target.applicationInfo.banner)!!.renderAt(320, 180)
            assertEquals("dark TV banner background", Color.rgb(0x0D, 0x10, 0x17), banner.getPixel(0, 0))
            assertEquals("gold TV banner tile", gold, banner.getPixel(57, 71))
            assertEquals("TV banner gamepad body", brown, banner.getPixel(57, 88))
        } else {
            assertEquals(0, target.applicationInfo.banner)
        }
    }

    @Test fun launcherSubmitsSignInByNativeInputWithoutOpeningPrivateScreens() {
        val instrument = InstrumentationRegistry.getInstrumentation()
        val target = instrument.targetContext
        val category = if (BuildConfig.TV) Intent.CATEGORY_LEANBACK_LAUNCHER else Intent.CATEGORY_LAUNCHER
        val launcher = Intent(Intent.ACTION_MAIN).addCategory(category).setPackage(target.packageName)
        val info = target.packageManager.resolveActivity(launcher, 0)!!.activityInfo
        launcher.component = ComponentName(info.packageName, info.name)
        launcher.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TASK)
        val activity = instrument.startActivitySync(launcher) as MainActivity
        try {
            instrument.waitForIdleSync()
            val address = activity.findViewWithTag<EditText>("server-address")
            val username = activity.findViewWithTag<EditText>("username")
            val password = activity.findViewWithTag<EditText>("password")
            val signIn = activity.findViewWithTag<Button>("sign-in")
            awaitWindowFocus(instrument, activity)
            instrument.runOnMainSync { address.setText("http://invalid.example") }
            if (BuildConfig.TV) {
                assertSame(address, activity.currentFocus)
                listOf(username, password, signIn).forEach {
                    sendDpad(instrument, KeyEvent.KEYCODE_DPAD_DOWN)
                    instrument.waitForIdleSync()
                    assertSame(it, activity.currentFocus)
                }
                sendDpad(instrument, KeyEvent.KEYCODE_DPAD_CENTER)
            } else {
                val location = IntArray(2)
                signIn.getLocationOnScreen(location)
                val x = location[0] + signIn.width / 2f
                val y = location[1] + signIn.height / 2f
                val down = SystemClock.uptimeMillis()
                for (action in listOf(MotionEvent.ACTION_DOWN, MotionEvent.ACTION_UP)) {
                    val event = MotionEvent.obtain(down, SystemClock.uptimeMillis(), action, x, y, 0)
                    event.source = InputDevice.SOURCE_TOUCHSCREEN
                    try { instrument.sendPointerSync(event) } finally { event.recycle() }
                }
            }
            instrument.waitForIdleSync()
            assertNotNull(address.error)
            assertNull(activity.window.decorView.findViewWithTag<View>("settings"))
            assertNull(activity.window.decorView.findViewWithTag<View>("catalog"))
            assertSame(address, activity.currentFocus)
        } finally {
            instrument.runOnMainSync { activity.finish() }
        }
    }

    private fun awaitWindowFocus(instrument: Instrumentation, activity: MainActivity) {
        val deadline = SystemClock.uptimeMillis() + 15_000
        do {
            var focused = false
            instrument.runOnMainSync { focused = activity.hasWindowFocus() }
            if (focused) return
            SystemClock.sleep(50)
        } while (SystemClock.uptimeMillis() < deadline)
        fail("Sign-in window did not receive input focus")
    }

    private fun sendDpad(instrument: Instrumentation, keyCode: Int) {
        val down = SystemClock.uptimeMillis()
        for (action in listOf(KeyEvent.ACTION_DOWN, KeyEvent.ACTION_UP)) {
            val event = KeyEvent(down, SystemClock.uptimeMillis(), action, keyCode, 0, 0,
                KeyCharacterMap.VIRTUAL_KEYBOARD, 0, 0, InputDevice.SOURCE_DPAD)
            assertTrue("D-pad event was not injected", instrument.uiAutomation.injectInputEvent(event, true))
        }
    }

    private fun <T : View> MainActivity.findViewWithTag(tag: String): T = window.decorView.findViewWithTag(tag)

    private fun Drawable.renderAt(width: Int, height: Int): Bitmap =
        Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888).also { bitmap ->
            setBounds(0, 0, width, height)
            draw(Canvas(bitmap))
        }
}
