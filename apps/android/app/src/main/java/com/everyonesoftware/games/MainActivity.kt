package com.everyonesoftware.games

import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.StateListDrawable
import android.os.Bundle
import android.text.InputFilter
import android.text.TextUtils
import android.text.InputType
import android.view.Gravity
import android.view.KeyEvent
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.widget.*
import androidx.activity.ComponentActivity
import androidx.activity.OnBackPressedCallback
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import androidx.lifecycle.lifecycleScope
import kotlinx.coroutines.launch

class MainActivity : ComponentActivity() {
    private val model by viewModels<GamesModel>()
    private val tv get() = BuildConfig.TV
    private enum class Page { LIBRARY, SETTINGS, DETAIL }
    private var page = Page.LIBRARY
    private var gameId: String? = null
    private var libraryFocus: String? = null
    private var retainedFocus: String? = null
    private lateinit var root: FrameLayout
    private var status: TextView? = null
    private var signInForm: SignInForm? = null
    private val surface = Color.rgb(25, 31, 40)
    private val white = Color.rgb(237, 240, 243)
    private val muted = Color.rgb(169, 180, 196)
    private val sage = Color.rgb(169, 217, 155)
    private val ink = Color.rgb(14, 18, 24)

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        if (tv) {
            // Keep the remote on the form until the user explicitly opens a field's IME.
            val resizeMode = window.attributes.softInputMode and WindowManager.LayoutParams.SOFT_INPUT_MASK_STATE.inv()
            window.setSoftInputMode(resizeMode or WindowManager.LayoutParams.SOFT_INPUT_STATE_ALWAYS_HIDDEN)
        }
        root = FrameLayout(this).apply { setBackgroundColor(ink) }
        ViewCompat.setOnApplyWindowInsetsListener(root) { view, insets ->
            val bars = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout())
            val ime = insets.getInsets(WindowInsetsCompat.Type.ime())
            view.setPadding(bars.left, bars.top, bars.right, maxOf(bars.bottom, ime.bottom))
            insets
        }
        setContentView(root)
        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                if (page == Page.LIBRARY || model.screen.value !is GamesScreen.SignedIn) {
                    isEnabled = false; onBackPressedDispatcher.onBackPressed(); return
                }
                open(Page.LIBRARY)
            }
        })
        model.start()
        render()
        lifecycleScope.launch {
            model.screen.collect { screen ->
                if (screen is GamesScreen.SignedOut) {
                    val form = signInForm
                    if (form == null) render() else form.bind(screen)
                    return@collect
                }
                render()
            }
        }
        lifecycleScope.launch { model.update.collect { status?.text = updateMessage(it) } }
    }

    override fun onPause() {
        val wasPrivate = model.screen.value is GamesScreen.SignedIn
        if (wasPrivate && tv) retainedFocus = currentFocus?.tag as? String
        model.leaveForeground()
        // Detach private views before a subsequent resume can draw them.
        if (wasPrivate) render()
        super.onPause()
    }

    override fun onResume() {
        super.onResume()
        model.enterForeground()
    }

    private fun open(next: Page) {
        if (model.canShowPrivate()) page = next
        render()
    }

    private fun render() {
        if (model.screen.value is GamesScreen.SignedIn) model.canShowPrivate()
        val previousFocus = if (tv) currentFocus?.tag as? String else null
        status = null
        signInForm = null
        root.removeAllViews()
        val content = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            val horizontal = dp(if (tv) 48 else 20)
            setPadding(horizontal, dp(if (tv) 26 else 14), horizontal, dp(12))
        }
        when (val screen = model.screen.value) {
            is GamesScreen.SignedOut -> {
                page = Page.LIBRARY
                gameId = null
                libraryFocus = null
                retainedFocus = null
                addScrollable(content)
                signIn(content, screen)
            }
            GamesScreen.CheckingSession -> {
                addScrollable(content)
                content.addView(text("Games", if (tv) 34 else 29, sage, bold = true))
                content.addView(text("Verifying your session…", 17, muted).apply {
                    accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
                }, row(top = 10))
            }
            GamesScreen.SessionUnavailable -> {
                addScrollable(content)
                content.addView(text("Games", if (tv) 34 else 29, sage, bold = true))
                content.addView(text("Couldn't verify your Games session. Try again or sign out.", 17, muted).apply {
                    accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
                }, row(top = 10))
                val retry = button("Try again", "retry-session") { model.retrySession() }
                content.addView(retry, row(top = 14, width = -2))
                content.addView(button("Sign out", "sign-out") { model.signOut() }, row(top = 8, width = -2))
                focus(retry)
            }
            GamesScreen.SigningOut, GamesScreen.SignOutUnconfirmed -> {
                addScrollable(content)
                content.addView(text("Games", if (tv) 34 else 29, sage, bold = true))
                val unconfirmed = screen == GamesScreen.SignOutUnconfirmed
                val message = if (unconfirmed) {
                    "Couldn't confirm sign-out. Your library is hidden, but reopening Games may restore your session."
                } else "Signing out…"
                content.addView(text(message, 17, muted).apply {
                    accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
                }, row(top = 10))
                if (unconfirmed) {
                    val retry = button("Retry sign-out", "retry-sign-out") { model.signOut() }
                    content.addView(retry, row(top = 14, width = -2))
                    focus(retry)
                }
            }
            is GamesScreen.SignedIn -> {
                if (page == Page.DETAIL && screen.catalog !is Catalog.Loading && selectedGame() == null) {
                    page = Page.LIBRARY
                }
                renderSignedIn(content, screen)
                (retainedFocus ?: previousFocus)?.let { tag ->
                    root.findViewWithTag<View>(tag)?.let { focus(it); retainedFocus = null }
                }
                if (screen.catalog !is Catalog.Loading) retainedFocus = null
            }
        }
    }

    private fun addScrollable(content: LinearLayout) {
        root.addView(ScrollView(this).apply { isFillViewport = true; addView(content) }, FrameLayout.LayoutParams(-1, -1))
    }

    private fun renderSignedIn(content: LinearLayout, screen: GamesScreen.SignedIn) {
        if (page == Page.LIBRARY) {
            root.addView(content, FrameLayout.LayoutParams(-1, -1))
            library(content, screen.catalog)
        } else {
            addScrollable(content)
            when (page) {
                Page.SETTINGS -> settings(content, screen.account)
                Page.DETAIL -> detail(content)
                Page.LIBRARY -> Unit
            }
        }
    }

    private fun library(content: LinearLayout, state: Catalog) {
        val toolbar = LinearLayout(this).apply { gravity = Gravity.CENTER_VERTICAL }
        toolbar.addView(text("Games", if (tv) 30 else 23, sage, bold = true), LinearLayout.LayoutParams(0, -2, 1f))
        val settings = button("Settings", "settings") { libraryFocus = "settings"; open(Page.SETTINGS) }
        toolbar.addView(settings)
        content.addView(toolbar)
        content.addView(text("Library", if (tv) 36 else 32, white, bold = true), row(top = 14))
        when (state) {
            Catalog.Loading -> {
                content.addView(text("Loading library…", 17, muted), row(top = 10))
                if (libraryFocus == "settings") focus(settings)
            }
            Catalog.Failed -> libraryMessage(content, "Couldn't load the library. Try again.", settings, "Retry", "retry") {
                libraryFocus = "retry"; model.refresh()
            }
            is Catalog.Ready -> if (state.games.isEmpty()) {
                libraryMessage(content, "This server’s library is empty.", settings, "Refresh", "refresh") { model.refresh() }
            } else {
                val controls = LinearLayout(this).apply { gravity = Gravity.CENTER_VERTICAL }
                val refresh = button("Refresh", "refresh") { libraryFocus = "refresh"; model.refresh() }
                controls.addView(refresh)
                content.addView(controls, row(top = 10, bottom = 8))
                val list: AbsListView = if (tv) GridView(this).apply {
                    numColumns = 2
                    horizontalSpacing = dp(12)
                    verticalSpacing = dp(10)
                    stretchMode = GridView.STRETCH_COLUMN_WIDTH
                } else ListView(this).apply {
                    divider = null
                    dividerHeight = dp(8)
                }
                list.id = View.generateViewId()
                list.tag = "catalog"
                list.selector = StateListDrawable().apply {
                    addState(intArrayOf(android.R.attr.state_focused), selection(sage, sage))
                    addState(intArrayOf(android.R.attr.state_pressed), selection(sage, sage))
                    addState(intArrayOf(), selection(Color.TRANSPARENT, Color.TRANSPARENT))
                }
                list.setDrawSelectorOnTop(true)
                list.adapter = GameAdapter(state.games)
                list.setOnItemClickListener { parent, _, index, _ ->
                    if (!parent.isAttachedToWindow || !model.canShowPrivate()) return@setOnItemClickListener
                    gameId = state.games[index].id
                    libraryFocus = "catalog"
                    open(Page.DETAIL)
                }
                content.addView(list, LinearLayout.LayoutParams(-1, 0, 1f))
                if (tv) {
                    list.nextFocusUpId = refresh.id
                    refresh.nextFocusDownId = list.id
                    refresh.nextFocusUpId = settings.id
                    settings.nextFocusDownId = refresh.id
                }
                val index = state.games.indexOfFirst { it.id == gameId }
                if (index >= 0) list.setSelection(index)
                focus(when (libraryFocus) { "settings" -> settings; "refresh" -> refresh; else -> list })
            }
        }
    }

    private fun libraryMessage(content: LinearLayout, message: String, settings: View, label: String, tag: String, action: () -> Unit) {
        content.addView(text(message, 17, muted).apply { this.tag = "library-message" }, row(top = 10))
        val primary = button(label, tag, action)
        content.addView(primary, row(top = 16, width = -2))
        primary.nextFocusUpId = settings.id
        settings.nextFocusDownId = primary.id
        focus(if (libraryFocus == "settings") settings else primary)
    }

    private fun settings(content: LinearLayout, account: Account) {
        header(content, "Settings")
        content.addView(text("Current Version: ${BuildConfig.VERSION_NAME}", 21, white, bold = true).apply { tag = "version" }, row(top = 18))
        val check = button("Check for updates", "check") { if (model.canShowPrivate()) model.checkForUpdates() }
        content.addView(check, row(top = 14, width = -2))
        status = text(updateMessage(model.update.value), 16, muted).apply {
            tag = "update-status"
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        }
        content.addView(status, row(top = 12))
        content.addView(text("Signed in as ${account.username}", 17, white), row(top = 20))
        val signOut = button("Sign out", "sign-out", model::signOut)
        content.addView(signOut, row(top = 8, width = -2))
        check.nextFocusDownId = signOut.id
        signOut.nextFocusUpId = check.id
        focus(check)
    }

    private fun signIn(content: LinearLayout, screen: GamesScreen.SignedOut) {
        content.addView(text("Games", if (tv) 34 else 29, sage, bold = true))
        content.addView(text("Sign in to Games", 22, white, bold = true), row(top = 10))
        val address = signInField(content, "Server URL", "server-address", "https://games.example",
            InputType.TYPE_TEXT_VARIATION_URI, 512).apply { setText(model.server) }
        val username = signInField(content, "Username", "username", "", InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS, 64)
        val password = signInField(content, "Password", "password", "", InputType.TYPE_TEXT_VARIATION_PASSWORD, 256)
        val submit = button("Sign in", "sign-in") {
            val origin = serverOrigin(address.text.toString())
            val name = username.text.toString().trim()
            val secret = password.text.toString()
            when {
                origin == null -> fieldError(address, "Enter a bare HTTPS server URL, without credentials or a path.")
                name.isEmpty() -> fieldError(username, "Enter your username.")
                secret.isEmpty() -> fieldError(password, "Enter your password.")
                secret.toByteArray(Charsets.UTF_8).size > 256 -> fieldError(password, "The password is too long.")
                else -> {
                    password.text.clear()
                    getSystemService(InputMethodManager::class.java).hideSoftInputFromWindow(address.windowToken, 0)
                    model.signIn(origin, name, secret)
                }
            }
        }
        content.addView(submit, row(top = 14, width = -2))
        val message = text("", 16, muted).apply {
            tag = "sign-in-status"
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        }
        content.addView(message, row(top = 8))
        val fields = listOf(address, username, password)
        (fields + submit).zipWithNext().forEach { (previous, next) ->
            previous.nextFocusDownId = next.id
            previous.nextFocusForwardId = next.id
            next.nextFocusUpId = previous.id
        }
        password.imeOptions = EditorInfo.IME_ACTION_DONE or EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING
        password.setOnEditorActionListener { _, action, _ ->
            if (action == EditorInfo.IME_ACTION_DONE && submit.isEnabled) { submit.performClick(); true } else false
        }
        signInForm = SignInForm(fields, submit, message).also { it.bind(screen) }
        if (!screen.pending) focus(if (model.server.isEmpty()) address else username)
    }

    private fun signInField(content: LinearLayout, label: String, tag: String, hint: String, variation: Int, limit: Int): EditText {
        val field = EditText(this).apply {
            id = View.generateViewId()
            this.tag = tag
            this.hint = hint
            isSingleLine = true
            inputType = InputType.TYPE_CLASS_TEXT or variation
            imeOptions = EditorInfo.IME_ACTION_NEXT or EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING
            filters = arrayOf(InputFilter.LengthFilter(limit))
            isSaveEnabled = false
            importantForAutofill = View.IMPORTANT_FOR_AUTOFILL_NO
            if (tv) {
                // A single-line EditText can consume vertical D-pad keys as cursor input.
                setOnKeyListener { field, key, event ->
                    if (event.action != KeyEvent.ACTION_DOWN) return@setOnKeyListener false
                    val nextId = when (key) {
                        KeyEvent.KEYCODE_DPAD_UP -> field.nextFocusUpId
                        KeyEvent.KEYCODE_DPAD_DOWN -> field.nextFocusDownId
                        else -> View.NO_ID
                    }
                    nextId != View.NO_ID && field.rootView.findViewById<View>(nextId)?.requestFocus() == true
                }
                background = StateListDrawable().apply {
                    addState(intArrayOf(android.R.attr.state_focused), selection(surface, sage, filled = true))
                    addState(intArrayOf(), selection(surface, surface, filled = true))
                }
                setPadding(dp(12), dp(7), dp(12), dp(7))
            }
        }
        content.addView(text(label, 16, white, bold = true).apply { labelFor = field.id }, row(top = 10))
        content.addView(field)
        return field
    }

    private fun fieldError(field: EditText, message: String) {
        field.error = message
        field.requestFocus()
    }

    private class SignInForm(private val fields: List<EditText>, private val submit: Button, private val message: TextView) {
        fun bind(screen: GamesScreen.SignedOut) {
            fields.forEach { it.isEnabled = !screen.pending }
            submit.isEnabled = !screen.pending
            message.text = if (screen.pending) "Signing in…" else when (screen.problem) {
                SignInProblem.REJECTED -> "Username or password is incorrect."
                SignInProblem.THROTTLED -> "Too many sign-in attempts. Try again later."
                SignInProblem.UNAVAILABLE -> "Couldn't sign in. Check the server URL and try again."
                SignInProblem.SESSION_ENDED -> "Your session ended. Sign in again."
                SignInProblem.SESSION_UNVERIFIED -> "Couldn't verify your session. Sign in again."
                null -> ""
            }
            if (!screen.pending && BuildConfig.TV && submit.rootView.findFocus() !in fields) {
                val target = if (screen.problem == SignInProblem.REJECTED) fields.last() else submit
                if (screen.problem != null) target.requestFocus()
            }
        }
    }

    private fun detail(content: LinearLayout) {
        header(content, "Game details")
        val game = selectedGame()
        if (game != null) {
            content.addView(text(game.title, if (tv) 38 else 29, white, bold = true).apply { tag = "game-title" }, row(top = 28))
            content.addView(text(game.platformName, 19, sage), row(top = 8))
            content.addView(text("Playing games is not available in this build.", 17, muted), row(top = 18))
        }
    }

    private fun selectedGame() = ((model.screen.value as? GamesScreen.SignedIn)?.catalog as? Catalog.Ready)
        ?.games?.find { it.id == gameId }

    private fun header(content: LinearLayout, title: String) {
        val back = button("Back", "back") { open(Page.LIBRARY) }
        content.addView(back, row(width = -2))
        content.addView(text(title, if (tv) 34 else 29, white, bold = true), row(top = 15))
        focus(back)
    }

    private fun updateMessage(update: UpdateStatus): String = when (update) {
        UpdateStatus.Unavailable -> "Update checking is unavailable for this build."
        UpdateStatus.Checking -> "Checking for updates…"
        UpdateStatus.Current -> "You’re up to date."
        UpdateStatus.Failed -> "Couldn't check for updates. Try again."
        is UpdateStatus.Available -> "Update available: Games ${update.version}. Installing updates isn't supported in this build."
    }

    private inner class GameAdapter(private val games: List<Game>) : BaseAdapter() {
        override fun getCount() = games.size
        override fun getItem(position: Int) = games[position]
        override fun getItemId(position: Int) = position.toLong()
        override fun getView(position: Int, recycled: View?, parent: ViewGroup): View {
            val card = recycled as? LinearLayout ?: LinearLayout(this@MainActivity).apply {
                orientation = LinearLayout.VERTICAL
                setPadding(dp(18), dp(12), dp(18), dp(12))
                background = selection(surface, surface, filled = true)
                minimumHeight = dp(if (tv) 82 else 72)
                addView(text("", 18, white, bold = true).apply { maxLines = 2; ellipsize = TextUtils.TruncateAt.END })
                addView(text("", 14, muted))
            }
            val game = getItem(position)
            (card.getChildAt(0) as TextView).text = game.title
            (card.getChildAt(1) as TextView).text = game.platformName
            return card
        }
    }

    private fun dp(value: Int) = (value * resources.displayMetrics.density + 0.5f).toInt()
    private fun row(top: Int = 0, bottom: Int = 0, width: Int = -1) = LinearLayout.LayoutParams(width, -2).apply {
        topMargin = dp(top); bottomMargin = dp(bottom)
    }
    private fun focus(view: View) { if (tv) view.requestFocus() }
    private fun text(label: String, size: Int, color: Int, bold: Boolean = false) = TextView(this).apply {
        text = label; textSize = size.toFloat(); setTextColor(color)
        if (bold) setTypeface(typeface, Typeface.BOLD)
    }
    private fun selection(fill: Int, stroke: Int, filled: Boolean = false) = GradientDrawable().apply {
        cornerRadius = dp(12).toFloat()
        setColor(if (filled) fill else Color.TRANSPARENT)
        setStroke(dp(2), stroke)
    }
    private fun button(label: String, name: String, action: () -> Unit) = Button(this).apply {
        id = View.generateViewId()
        tag = name
        text = label
        isAllCaps = false
        minimumHeight = dp(48)
        textSize = 15f
        setTextColor(ColorStateList(arrayOf(intArrayOf(android.R.attr.state_focused), intArrayOf()), intArrayOf(ink, white)))
        setPadding(dp(15), dp(8), dp(15), dp(8))
        background = StateListDrawable().apply {
            addState(intArrayOf(android.R.attr.state_focused), selection(sage, sage, filled = true))
            addState(intArrayOf(android.R.attr.state_pressed), selection(surface, sage, filled = true))
            addState(intArrayOf(), selection(surface, surface, filled = true))
        }
        setOnClickListener { if (it.isAttachedToWindow) action() }
    }
}