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
import android.view.View
import android.view.ViewGroup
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
    private enum class Page { LIBRARY, SETTINGS, SERVER, DETAIL }
    private var page = Page.LIBRARY
    private var gameId: String? = null
    private var libraryFocus: String? = null
    private lateinit var root: FrameLayout
    private var status: TextView? = null
    private val surface = Color.rgb(25, 31, 40)
    private val white = Color.rgb(237, 240, 243)
    private val muted = Color.rgb(169, 180, 196)
    private val sage = Color.rgb(169, 217, 155)
    private val ink = Color.rgb(14, 18, 24)

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        page = savedInstanceState?.getString("page")?.let(Page::valueOf) ?: Page.LIBRARY
        gameId = savedInstanceState?.getString("game")
        libraryFocus = savedInstanceState?.getString("focus")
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
                if (page == Page.LIBRARY) { isEnabled = false; onBackPressedDispatcher.onBackPressed(); return }
                open(Page.LIBRARY)
            }
        })
        model.start()
        render()
        lifecycleScope.launch {
            model.catalog.collect {
                when (page) {
                    Page.LIBRARY -> render()
                    Page.DETAIL -> if (it is Catalog.Ready && selectedGame() != null) render()
                        else if (it !is Catalog.Loading) open(Page.LIBRARY)
                    else -> Unit
                }
            }
        }
        lifecycleScope.launch { model.update.collect { status?.text = updateMessage(it) } }
    }

    override fun onSaveInstanceState(outState: Bundle) {
        outState.putString("page", page.name)
        outState.putString("game", gameId)
        outState.putString("focus", libraryFocus)
        super.onSaveInstanceState(outState)
    }

    private fun open(next: Page) { page = next; render() }

    private fun render() {
        status = null
        root.removeAllViews()
        val content = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            val horizontal = dp(if (tv) 48 else 20)
            setPadding(horizontal, dp(if (tv) 26 else 14), horizontal, dp(12))
        }
        if (page == Page.LIBRARY) {
            root.addView(content, FrameLayout.LayoutParams(-1, -1))
            library(content)
        } else {
            root.addView(ScrollView(this).apply { isFillViewport = true; addView(content) }, FrameLayout.LayoutParams(-1, -1))
            when (page) {
                Page.SETTINGS -> settings(content)
                Page.SERVER -> server(content)
                Page.DETAIL -> detail(content)
                Page.LIBRARY -> Unit
            }
        }
    }

    private fun library(content: LinearLayout) {
        val toolbar = LinearLayout(this).apply { gravity = Gravity.CENTER_VERTICAL }
        toolbar.addView(text("Games", if (tv) 30 else 23, sage, bold = true), LinearLayout.LayoutParams(0, -2, 1f))
        val settings = button("Settings", "settings") { libraryFocus = "settings"; open(Page.SETTINGS) }
        toolbar.addView(settings)
        content.addView(toolbar)
        content.addView(text("Library", if (tv) 36 else 32, white, bold = true), row(top = 14))
        when (val state = model.catalog.value) {
            Catalog.Disconnected -> libraryMessage(content, "Connect to a Games server to browse your library.", settings, "Connect to server", "connect") {
                libraryFocus = "connect"; open(Page.SERVER)
            }
            Catalog.Loading -> libraryMessage(content, "Loading library…", settings, "Server", "server") {
                libraryFocus = "server"; open(Page.SERVER)
            }
            Catalog.Failed -> libraryMessage(content, "Couldn't load the library. Check the server address and try again.", settings, "Retry", "retry") {
                libraryFocus = "retry"; model.refresh()
            }.also { actions -> actions.addView(button("Server", "server") { libraryFocus = "server"; open(Page.SERVER) }, spaced()) }
            is Catalog.Ready -> if (state.games.isEmpty()) {
                libraryMessage(content, "This server’s library is empty.", settings, "Refresh", "refresh") { model.refresh() }
                    .addView(button("Server", "server") { libraryFocus = "server"; open(Page.SERVER) }, spaced())
            } else {
                val controls = LinearLayout(this).apply { gravity = Gravity.CENTER_VERTICAL }
                val refresh = button("Refresh", "refresh") { libraryFocus = "refresh"; model.refresh() }
                val server = button("Server", "server") { libraryFocus = "server"; open(Page.SERVER) }
                controls.addView(refresh)
                controls.addView(server, spaced())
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
                list.setOnItemClickListener { _, _, index, _ ->
                    gameId = state.games[index].id
                    libraryFocus = "catalog"
                    open(Page.DETAIL)
                }
                content.addView(list, LinearLayout.LayoutParams(-1, 0, 1f))
                if (tv) {
                    list.nextFocusUpId = refresh.id
                    refresh.nextFocusDownId = list.id
                    server.nextFocusDownId = list.id
                    settings.nextFocusDownId = refresh.id
                }
                val index = state.games.indexOfFirst { it.id == gameId }
                if (index >= 0) list.setSelection(index)
                focus(when (libraryFocus) { "settings" -> settings; "server" -> server; "refresh" -> refresh; else -> list })
            }
        }
    }

    private fun libraryMessage(content: LinearLayout, message: String, settings: View, label: String, tag: String, action: () -> Unit): LinearLayout {
        content.addView(text(message, 17, muted).apply { this.tag = "library-message" }, row(top = 10))
        val controls = LinearLayout(this)
        val primary = button(label, tag, action)
        controls.addView(primary)
        content.addView(controls, row(top = 16))
        primary.nextFocusUpId = settings.id
        settings.nextFocusDownId = primary.id
        focus(if (libraryFocus == "settings") settings else primary)
        return controls
    }

    private fun settings(content: LinearLayout) {
        header(content, "Settings")
        content.addView(text("Current Version: ${BuildConfig.VERSION_NAME}", 21, white, bold = true).apply { tag = "version" }, row(top = 18))
        val check = button("Check for updates", "check", model::checkForUpdates)
        content.addView(check, row(top = 14, width = -2))
        status = text(updateMessage(model.update.value), 16, muted).apply {
            tag = "update-status"
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        }
        content.addView(status, row(top = 12))
        focus(check)
    }

    private fun server(content: LinearLayout) {
        header(content, "Games server")
        content.addView(text("Server address", 17, white, bold = true), row(top = 18))
        val address = EditText(this).apply {
            tag = "server-address"
            isSingleLine = true
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_URI
            filters = arrayOf(InputFilter.LengthFilter(512))
            hint = "https://games.example"
            contentDescription = "HTTPS server address"
            setText(model.server)
        }
        content.addView(address, row(top = 6))
        val save = button("Connect", "save-server") {
            val input = address.text.toString()
            if (libraryUrl(input) == null) {
                address.error = "Enter a bare HTTPS server address, without credentials or path."
                address.requestFocus()
            } else {
                getSystemService(InputMethodManager::class.java).hideSoftInputFromWindow(address.windowToken, 0)
                model.setServer(input)
                libraryFocus = null
                open(Page.LIBRARY)
            }
        }
        content.addView(save, row(top = 14, width = -2))
        if (model.server.isNotEmpty()) content.addView(button("Disconnect", "disconnect") {
            model.disconnect(); libraryFocus = null; gameId = null; open(Page.LIBRARY)
        }, row(top = 10, width = -2))
        focus(save)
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

    private fun selectedGame() = (model.catalog.value as? Catalog.Ready)?.games?.find { it.id == gameId }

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
    private fun spaced() = LinearLayout.LayoutParams(-2, -2).apply { marginStart = dp(10) }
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
        setOnClickListener { action() }
    }
}
