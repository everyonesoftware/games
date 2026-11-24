package com.everyonesoftware.games

import android.content.ComponentName
import android.content.Intent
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
}
