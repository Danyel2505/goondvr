package app.goondvr.remote

import android.Manifest
import android.app.Activity
import android.app.AlertDialog
import android.content.ClipboardManager
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.text.Editable
import android.text.InputType
import android.text.TextWatcher
import android.view.View
import android.view.ViewGroup
import android.widget.ArrayAdapter
import android.widget.BaseAdapter
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ListView
import android.widget.ProgressBar
import android.widget.ScrollView
import android.widget.Spinner
import android.widget.Switch
import android.widget.TextView
import android.widget.Toast
import app.goondvr.remote.core.Api
import app.goondvr.remote.core.Chan
import app.goondvr.remote.core.Field
import app.goondvr.remote.core.Form
import app.goondvr.remote.core.PairLink
import app.goondvr.remote.core.Pc
import app.goondvr.remote.core.State
import app.goondvr.remote.core.snapshot

/**
 * The whole app is this one activity: a stack of screens drawn in code with the plain Android widgets (no
 * libraries), so the APK stays small and light. A screen that shows live data refreshes itself only while it
 * is on screen (see [every]).
 */
class MainActivity : Activity() {
    private lateinit var store: Store
    private val main = Handler(Looper.getMainLooper())
    private val stack = ArrayList<() -> Unit>()
    private var leave: (() -> Unit)? = null
    private var resumed = false

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        store = Store(this)
        stack.add { home() }
        open(intent)
        Poll.sync(this, store)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        open(intent)
        if (resumed) render()
    }

    override fun onResume() {
        super.onResume()
        resumed = true
        render()
    }

    override fun onPause() {
        resumed = false
        stop()
        super.onPause()
    }

    @Deprecated("the app only uses the classic back button")
    override fun onBackPressed() {
        if (stack.size > 1) {
            stack.removeAt(stack.size - 1)
            render()
        } else {
            super.onBackPressed()
        }
    }

    // ---- navigation

    /** A pairing link (goondvr://pair?...) opens the pairing screen; a notification opens its PC. */
    private fun open(i: Intent?) {
        val link = i?.data?.toString()
        val pcId = i?.getStringExtra("pc")
        i?.data = null
        i?.removeExtra("pc")
        if (link == null && pcId == null) return
        while (stack.size > 1) stack.removeAt(stack.size - 1)
        if (link != null) {
            stack.add { pairScreen(link) }
        } else {
            store.pcs().firstOrNull { it.id == pcId }?.let { pc -> stack.add { pcScreen(pc) } }
        }
    }

    private fun render() {
        stop()
        stack[stack.size - 1].invoke()
    }

    private fun push(screen: () -> Unit) {
        stack.add(screen)
        render()
    }

    private fun stop() {
        leave?.invoke()
        leave = null
    }

    /** Runs [work] now and every [ms] while this screen is shown. */
    private fun every(ms: Long, work: () -> Unit) {
        var alive = true
        val r = object : Runnable {
            override fun run() {
                if (!alive) return
                work()
                main.postDelayed(this, ms)
            }
        }
        main.post(r)
        leave = {
            alive = false
            main.removeCallbacks(r)
        }
    }

    private fun toast(s: String) = Toast.makeText(this, s, Toast.LENGTH_LONG).show()

    private fun ask(msg: String, yes: String, then: () -> Unit) {
        AlertDialog.Builder(this).setMessage(msg).setNegativeButton("Cancelar", null)
            .setPositiveButton(yes) { _, _ -> then() }.show()
    }

    private fun askNotifications() {
        if (Build.VERSION.SDK_INT >= 33 && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), 1)
        }
    }

    // ---- home: the paired PCs

    private fun home() {
        val pcs = store.pcs()
        val info = HashMap<String, String>()
        val lv = ListView(this)
        val head = column()
        head.addView(text("GoondVR Remote", 22f, FG, true))
        head.addView(button("Añadir PC") { push { pairScreen(null) } })
        if (pcs.isEmpty()) {
            head.addView(
                text(
                    "Aún no hay ningún PC. En el PC abre Ajustes → Mobile, activa el acceso y crea un enlace; " +
                        "luego pégalo aquí. El teléfono y el PC deben estar en la misma red de Tailscale.",
                    14f,
                    MUTED,
                ),
            )
        }
        lv.addHeaderView(head, null, false)
        val ad = object : BaseAdapter() {
            override fun getCount() = pcs.size
            override fun getItem(position: Int): Any = pcs[position]
            override fun getItemId(position: Int) = position.toLong()
            override fun getView(position: Int, convertView: View?, parent: ViewGroup?): View {
                val pc = pcs[position]
                val box = column(14)
                box.addView(text(pc.name, 17f, FG, true))
                box.addView(text(pc.host + ":" + pc.port, 12f, MUTED))
                box.addView(text(info[pc.id] ?: "Comprobando…", 13f, MUTED))
                return box
            }
        }
        lv.adapter = ad
        lv.setOnItemClickListener { _, _, pos, _ ->
            val i = pos - lv.headerViewsCount
            if (i in pcs.indices) push { pcScreen(pcs[i]) }
        }
        lv.setOnItemLongClickListener { _, _, pos, _ ->
            val i = pos - lv.headerViewsCount
            if (i in pcs.indices) {
                val pc = pcs[i]
                ask(
                    "¿Olvidar «${pc.name}» en este teléfono? Para cortar también el acceso desde el PC, " +
                        "elimina el teléfono en Ajustes → Mobile del PC.",
                    "Olvidar",
                ) {
                    store.forget(pc.id)
                    Poll.sync(this, store)
                    render()
                }
            }
            true
        }
        setContentView(lv)
        every(10_000) {
            for (pc in pcs) {
                Io.pool.execute {
                    val s = try {
                        summary(Api(pc).state())
                    } catch (e: Exception) {
                        "Sin conexión"
                    }
                    main.post {
                        info[pc.id] = s
                        ad.notifyDataSetChanged()
                    }
                }
            }
        }
    }

    // ---- pairing

    private fun pairScreen(prefill: String?) {
        val root = column()
        root.addView(text("Añadir PC", 22f, FG, true))
        root.addView(
            text(
                "1. En el PC: Ajustes → Mobile → activa el acceso → «Crear enlace».\n" +
                    "2. Copia el enlace y pégalo aquí (puedes enviártelo por un chat).\n" +
                    "3. Comprueba que la huella coincide con la que muestra el PC.",
                14f,
                MUTED,
            ),
        )
        val link = EditText(this)
        link.hint = "goondvr://pair?…"
        link.inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
        link.minLines = 3
        link.setText(prefill ?: "")
        val name = EditText(this)
        name.hint = "Nombre de este teléfono"
        name.setText(Build.MODEL)
        name.setSingleLine()
        val what = text("", 13f, MUTED)
        val go = button("Emparejar") {}
        go.isEnabled = false

        fun check() {
            val l = PairLink.parse(link.text.toString())
            go.isEnabled = l != null
            what.text = when {
                l != null -> "Se emparejará con «${l.name}» (${l.host}:${l.port}).\nHuella: " + l.fp.take(16).chunked(4).joinToString(" ") + " …"
                link.text.isBlank() -> ""
                else -> "El enlace no es válido."
            }
        }
        link.addTextChangedListener(object : TextWatcher {
            override fun afterTextChanged(s: Editable?) = check()
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) {}
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) {}
        })
        root.addView(link)
        root.addView(
            button("Pegar") {
                val clip = getSystemService(ClipboardManager::class.java).primaryClip
                val t = if (clip != null && clip.itemCount > 0) clip.getItemAt(0).coerceToText(this).toString() else ""
                if (t.isNotBlank()) link.setText(t)
            },
        )
        root.addView(name)
        root.addView(what)
        root.addView(go)
        go.setOnClickListener {
            val l = PairLink.parse(link.text.toString()) ?: return@setOnClickListener
            val device = name.text.toString().trim().ifEmpty { Build.MODEL }
            go.isEnabled = false
            what.text = "Emparejando…"
            Io.pool.execute {
                try {
                    val got = Api(l.host, l.port, l.fp, null).pair(l.code, device)
                    val pc = Pc(l.fp, got.name.ifEmpty { l.name }, l.host, l.port, l.fp, got.token)
                    store.add(pc)
                    main.post {
                        stack.removeAt(stack.size - 1)
                        push { pcScreen(pc) }
                    }
                } catch (e: Exception) {
                    main.post {
                        what.text = explain(e)
                        go.isEnabled = true
                    }
                }
            }
        }
        check()
        setContentView(ScrollView(this).also { it.addView(root) })
    }

    // ---- one PC

    private fun pcScreen(pc: Pc) {
        val api = Api(pc)
        var st: State? = null
        var bad: String? = null
        var rows: List<Chan> = emptyList()
        var busy = false
        lateinit var ad: BaseAdapter
        val thumbs = Thumbs { ad.notifyDataSetChanged() }

        val head = column(12)
        head.addView(text(pc.name, 22f, FG, true))
        val sub = text("Conectando…", 13f, MUTED)
        head.addView(sub)
        val bar = ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal)
        bar.max = 100
        head.addView(bar, LinearLayout.LayoutParams(MATCH, WRAP))
        val warn = text("", 13f, RED)
        warn.visibility = View.GONE
        head.addView(warn)
        val alertsBtn = button("") {}
        val buttons = LinearLayout(this)
        buttons.orientation = LinearLayout.HORIZONTAL
        val lp = { LinearLayout.LayoutParams(0, WRAP, 1f) }

        fun refresh() {
            if (busy) return
            busy = true
            Io.pool.execute {
                val r: Any = try {
                    api.state()
                } catch (e: Exception) {
                    e
                }
                main.post {
                    busy = false
                    if (r is State) {
                        st = r
                        bad = null
                        rows = r.channels.sortedWith(compareBy<Chan>({ it.rank }, { it.user.lowercase() }))
                        if (store.mode(pc.id) != 0) store.saveSnap(pc.id, snapshot(r))
                    } else {
                        bad = explain(r as Exception)
                    }
                    val s = st
                    sub.text = if (s != null) summary(s) else "Conectando…"
                    bar.visibility = if (s != null && s.disk.total > 0) View.VISIBLE else View.GONE
                    if (s != null) bar.progress = s.disk.pct.toInt()
                    warn.visibility = if (bad != null) View.VISIBLE else View.GONE
                    warn.text = bad ?: ""
                    alertsBtn.text = "Avisos: " + arrayOf("no", "elegidos", "todos")[store.mode(pc.id)]
                    ad.notifyDataSetChanged()
                }
            }
        }

        fun act(c: Chan, action: String) {
            Io.pool.execute {
                try {
                    api.action(c.id, action)
                    main.post { refresh() }
                } catch (e: Exception) {
                    main.post { toast(explain(e)) }
                }
            }
        }

        buttons.addView(button("Añadir canal") { addDialog(api) { refresh() } }, lp())
        buttons.addView(button("Ajustes") { push { formScreen(api, Api.GLOBAL, "Ajustes de " + pc.name) } }, lp())
        alertsBtn.setOnClickListener {
            AlertDialog.Builder(this).setTitle("Avisos de canales en vivo")
                .setSingleChoiceItems(
                    arrayOf("No avisar", "Solo canales elegidos (toca un canal → Avisarme)", "Todos los canales de este PC"),
                    store.mode(pc.id),
                ) { d, which ->
                    store.setMode(pc.id, which)
                    Poll.sync(this, store)
                    if (which != 0) askNotifications()
                    d.dismiss()
                    refresh()
                }.show()
        }
        buttons.addView(alertsBtn, lp())
        head.addView(buttons)

        val lv = ListView(this)
        lv.addHeaderView(head, null, false)
        ad = object : BaseAdapter() {
            override fun getCount() = rows.size
            override fun getItem(position: Int): Any = rows[position]
            override fun getItemId(position: Int) = position.toLong()
            override fun getView(position: Int, convertView: View?, parent: ViewGroup?): View {
                val h = (convertView?.tag as? Row) ?: Row(this@MainActivity)
                val c = rows[position]
                val watching = store.mode(pc.id) == 2 || c.id in store.watched(pc.id)
                h.name.text = (if (watching) "🔔 " else "") + c.user + (if (c.site != "chaturbate") " (${c.site})" else "")
                h.status.text = statusOf(c)
                h.status.setTextColor(if (c.rec) RED else if (c.live) GREEN else MUTED)
                h.extra.text = listOf(c.title, if (c.det.isNotEmpty() && c.det != "none") "Detector: " + c.det else "")
                    .filter { it.isNotEmpty() }.joinToString(" · ")
                h.img.setImageBitmap(thumbs.get(api, c))
                h.act.text = if (c.paused) "Reanudar" else "Pausar"
                h.act.setOnClickListener { act(c, if (c.paused) "resume" else "pause") }
                return h.root
            }
        }
        lv.adapter = ad
        lv.setOnItemClickListener { _, _, pos, _ ->
            val i = pos - lv.headerViewsCount
            if (i in rows.indices) channelMenu(pc, api, rows[i]) { refresh() }
        }
        setContentView(lv)
        every(5_000) { refresh() }
    }

    private fun channelMenu(pc: Pc, api: Api, c: Chan, after: () -> Unit) {
        val on = c.id in store.watched(pc.id)
        val items = arrayOf("Ajustes del canal", if (on) "Dejar de avisarme" else "Avisarme cuando esté en vivo", "Eliminar canal")
        AlertDialog.Builder(this).setTitle(c.user).setItems(items) { _, i ->
            when (i) {
                0 -> push { formScreen(api, Api.channelSettings(c.id), c.user) }
                1 -> {
                    store.setWatch(pc.id, c.id, !on)
                    if (!on && store.mode(pc.id) == 0) store.setMode(pc.id, 1)
                    Poll.sync(this, store)
                    if (!on) askNotifications()
                    after()
                }
                2 -> ask("¿Eliminar ${c.user} de ${pc.name}? Sus grabaciones no se borran.", "Eliminar") {
                    Io.pool.execute {
                        try {
                            api.action(c.id, "remove")
                            main.post { after() }
                        } catch (e: Exception) {
                            main.post { toast(explain(e)) }
                        }
                    }
                }
            }
        }.show()
    }

    private fun addDialog(api: Api, after: () -> Unit) {
        val names = EditText(this)
        names.hint = "usuario1, usuario2"
        names.inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
        val site = Spinner(this)
        site.adapter = ArrayAdapter(this, android.R.layout.simple_spinner_dropdown_item, arrayOf("chaturbate", "stripchat"))
        val box = column()
        box.addView(names)
        box.addView(site)
        AlertDialog.Builder(this).setTitle("Añadir canales").setView(box).setNegativeButton("Cancelar", null)
            .setPositiveButton("Añadir") { _, _ ->
                val n = names.text.toString()
                val s = site.selectedItem as String
                Io.pool.execute {
                    try {
                        val (added, errs) = api.add(n, s)
                        main.post {
                            toast((if (added > 0) "Añadidos: $added. " else "") + errs.joinToString("; "))
                            after()
                        }
                    } catch (e: Exception) {
                        main.post { toast(explain(e)) }
                    }
                }
            }.show()
    }

    // ---- settings: drawn from the list of fields the PC sends

    private fun formScreen(api: Api, path: String, title: String) {
        val root = column()
        root.addView(text(title, 20f, FG, true))
        val msg = text("Cargando…", 14f, MUTED)
        root.addView(msg)
        setContentView(ScrollView(this).also { it.addView(root) })
        Io.pool.execute {
            try {
                val form = api.form(path)
                main.post { fillForm(root, msg, api, path, form) }
            } catch (e: Exception) {
                main.post { msg.text = explain(e) }
            }
        }
    }

    private fun fillForm(root: LinearLayout, msg: TextView, api: Api, path: String, form: Form) {
        root.removeView(msg)
        val read = LinkedHashMap<String, () -> Any?>()
        val orig = HashMap<String, Any?>()
        var group = ""
        for (f in form.fields) {
            if (f.group != group) {
                group = f.group
                root.addView(text(group, 16f, GREEN, true).also { it.setPadding(0, dp(18), 0, dp(4)) })
            }
            orig[f.key] = f.value
            read[f.key] = fieldView(root, f)
            if (f.help.isNotEmpty()) root.addView(text(f.help, 12f, MUTED))
        }
        root.addView(
            button("Guardar") {
                val changed = LinkedHashMap<String, Any?>()
                for (f in form.fields) {
                    val v = read.getValue(f.key)()
                    if (v == null || (f.type == "int" && (v as Long) !in f.min.toLong()..f.max.toLong())) {
                        toast("«${f.label}»: valor no válido (${f.min} a ${f.max})")
                        return@button
                    }
                    if (v.toString() != orig[f.key]?.toString()) changed[f.key] = v
                }
                if (changed.isEmpty()) {
                    toast("Sin cambios")
                    return@button
                }
                Io.pool.execute {
                    try {
                        api.save(path, changed)
                        main.post {
                            toast("Guardado")
                            onBackPressed()
                        }
                    } catch (e: Exception) {
                        main.post { toast(explain(e)) }
                    }
                }
            },
        )
    }

    /** Adds the control of one field and returns how to read its value (null = not valid). */
    private fun fieldView(root: LinearLayout, f: Field): () -> Any? {
        when (f.type) {
            "bool" -> {
                val sw = Switch(this)
                sw.text = f.label
                sw.isChecked = f.value == true
                root.addView(sw)
                return { sw.isChecked }
            }
            "choice" -> {
                root.addView(text(f.label, 14f, FG))
                val sp = Spinner(this)
                sp.adapter = ArrayAdapter(this, android.R.layout.simple_spinner_dropdown_item, f.choices.map { it.l })
                sp.setSelection(f.choices.indexOfFirst { it.v == f.value?.toString() }.coerceAtLeast(0))
                root.addView(sp)
                return { f.choices.getOrNull(sp.selectedItemPosition)?.v }
            }
            else -> {
                root.addView(text(f.label, 14f, FG))
                val et = EditText(this)
                et.setSingleLine()
                et.setText(f.value?.toString() ?: "")
                if (f.type == "int") et.inputType = InputType.TYPE_CLASS_NUMBER
                root.addView(et)
                return if (f.type == "int") ({ et.text.toString().trim().toLongOrNull() }) else ({ et.text.toString() })
            }
        }
    }
}
