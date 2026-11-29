package com.everyonesoftware.games

import android.content.ComponentName
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.drawable.Drawable
import android.view.KeyEvent
import android.view.View
import android.widget.Button
import android.widget.TextView
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class LauncherTest {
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

    @Test fun launcherToSettingsAndBackByNativeInput() {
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
            val settings = activity.findViewWithTag<Button>("settings")
            assertEquals("Settings", settings.text.toString())
            assertEquals("Connect to a Games server to browse your library.", activity.findViewWithTag<TextView>("library-message").text.toString())
            if (BuildConfig.TV) {
                assertEquals("connect", activity.currentFocus?.tag)
                instrument.sendKeyDownUpSync(KeyEvent.KEYCODE_DPAD_UP)
                instrument.waitForIdleSync()
                assertSame(settings, activity.currentFocus)
                instrument.sendKeyDownUpSync(KeyEvent.KEYCODE_DPAD_CENTER)
            } else {
                val location = IntArray(2)
                settings.getLocationOnScreen(location)
                assertEquals(0, instrument.uiAutomation.executeShellCommand("input tap ${location[0] + settings.width / 2} ${location[1] + settings.height / 2}").use { descriptor ->
                    android.os.ParcelFileDescriptor.AutoCloseInputStream(descriptor).readBytes().size
                })
            }
            instrument.waitForIdleSync()
            assertEquals("Current Version: ${BuildConfig.VERSION_NAME}", activity.findViewWithTag<TextView>("version").text.toString())
            val check = activity.findViewWithTag<Button>("check")
            if (BuildConfig.TV) {
                assertSame(check, activity.currentFocus)
                instrument.sendKeyDownUpSync(KeyEvent.KEYCODE_DPAD_CENTER)
            } else instrument.runOnMainSync { check.performClick() }
            instrument.waitForIdleSync()
            assertEquals("Update checking is unavailable for this build.", activity.findViewWithTag<TextView>("update-status").text.toString())
            instrument.sendKeyDownUpSync(KeyEvent.KEYCODE_BACK)
            instrument.waitForIdleSync()
            assertEquals("Settings", activity.findViewWithTag<Button>("settings").text.toString())
            if (BuildConfig.TV) assertEquals("settings", activity.currentFocus?.tag)
        } finally {
            instrument.runOnMainSync { activity.finish() }
        }
    }

    private fun <T : View> MainActivity.findViewWithTag(tag: String): T = window.decorView.findViewWithTag(tag)

    private fun Drawable.renderAt(width: Int, height: Int): Bitmap =
        Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888).also { bitmap ->
            setBounds(0, 0, width, height)
            draw(Canvas(bitmap))
        }
}
