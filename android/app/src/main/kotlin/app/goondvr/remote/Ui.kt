package app.goondvr.remote

import android.content.Context
import android.graphics.Typeface
import android.text.TextUtils
import android.view.ViewGroup
import android.widget.Button
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import app.goondvr.remote.core.ApiException
import app.goondvr.remote.core.Chan
import app.goondvr.remote.core.State

val FG = 0xFFE8EAED.toInt()
val MUTED = 0xFF9AA0A6.toInt()
val RED = 0xFFFF6B6B.toInt()
val GREEN = 0xFF5FD38D.toInt()
val BOX = 0xFF1F2933.toInt()

const val MATCH = ViewGroup.LayoutParams.MATCH_PARENT
const val WRAP = ViewGroup.LayoutParams.WRAP_CONTENT

fun Context.dp(v: Int): Int = (v * resources.displayMetrics.density + 0.5f).toInt()

fun Context.column(pad: Int = 16): LinearLayout {
    val l = LinearLayout(this)
    l.orientation = LinearLayout.VERTICAL
    l.setPadding(dp(pad), dp(pad), dp(pad), dp(pad))
    return l
}

fun Context.text(s: CharSequence, size: Float = 15f, color: Int = FG, bold: Boolean = false): TextView {
    val t = TextView(this)
    t.text = s
    t.textSize = size
    t.setTextColor(color)
    if (bold) t.setTypeface(null, Typeface.BOLD)
    return t
}

fun Context.button(s: String, click: () -> Unit): Button {
    val b = Button(this)
    b.text = s
    b.isAllCaps = false
    b.setOnClickListener { click() }
    return b
}

/** A line of a list of channels. Built once and reused by the list (the tag points back to it). */
class Row(ctx: Context) {
    val img = ImageView(ctx)
    val name = ctx.text("", 16f, FG, true)
    val status = ctx.text("", 13f, MUTED)
    val extra = ctx.text("", 12f, MUTED)
    val act = ctx.button("") {}
    val root = LinearLayout(ctx)

    init {
        img.scaleType = ImageView.ScaleType.CENTER_CROP
        img.setBackgroundColor(BOX)
        name.maxLines = 1
        name.ellipsize = TextUtils.TruncateAt.END
        extra.maxLines = 1
        extra.ellipsize = TextUtils.TruncateAt.END
        act.minWidth = 0
        act.minimumWidth = 0
        act.minHeight = 0
        act.minimumHeight = 0
        act.textSize = 12f
        act.isFocusable = false
        val col = LinearLayout(ctx)
        col.orientation = LinearLayout.VERTICAL
        col.addView(name)
        col.addView(status)
        col.addView(extra)
        root.orientation = LinearLayout.HORIZONTAL
        root.gravity = android.view.Gravity.CENTER_VERTICAL
        root.setPadding(ctx.dp(12), ctx.dp(6), ctx.dp(12), ctx.dp(6))
        root.addView(img, LinearLayout.LayoutParams(ctx.dp(104), ctx.dp(58)))
        val lp = LinearLayout.LayoutParams(0, WRAP, 1f)
        lp.setMargins(ctx.dp(10), 0, ctx.dp(8), 0)
        root.addView(col, lp)
        root.addView(act, LinearLayout.LayoutParams(WRAP, WRAP))
        root.descendantFocusability = ViewGroup.FOCUS_BLOCK_DESCENDANTS
        root.tag = this
    }
}

fun ago(unix: Long): String {
    val s = System.currentTimeMillis() / 1000 - unix
    return when {
        s < 60 -> "ahora"
        s < 3600 -> "hace ${s / 60} min"
        s < 86400 -> "hace ${s / 3600} h"
        else -> "hace ${s / 86400} d"
    }
}

fun statusOf(c: Chan): String {
    val seen = if (c.seen > 0) " · visto " + ago(c.seen) else ""
    return when {
        c.rec -> "● Grabando" + (if (c.dur.isNotEmpty()) " · " + c.dur else "") + (if (c.size.isNotEmpty()) " · " + c.size else "")
        c.live -> "En vivo, sin grabar" + (if (c.viewers > 0) " · ${c.viewers} espectadores" else "")
        c.paused -> "Pausado$seen"
        c.wait -> "Esperando espacio en disco"
        else -> "Fuera de línea$seen"
    }
}

fun summary(s: State): String {
    val p = arrayListOf("Grabando ${s.recording}", "En vivo ${s.liveCount}", "${s.channels.size} canales")
    if (s.disk.total > 0) p.add("Disco ${s.disk.pct.toInt()} %")
    return p.joinToString(" · ")
}

private fun isCertError(e: Throwable?): Boolean {
    var c = e
    var n = 0
    while (c != null && n++ < 6) {
        if (c is java.security.cert.CertificateException) return true
        c = c.cause
    }
    return false
}

/** What went wrong, in words, plus the technical name in brackets so a report says exactly what happened. */
fun explain(e: Exception): String {
    val detail = " (" + e.javaClass.simpleName + ": " + (e.message ?: "").take(100) + ")"
    return when {
        e is ApiException && e.status == 401 -> "Este teléfono ya no está emparejado con el PC. Olvídalo y vuelve a emparejarlo."
        e is ApiException && e.status == 403 -> "El código es incorrecto o caducó. Crea un enlace nuevo en el PC (dura 10 minutos y sirve una vez)."
        e is ApiException && e.status == 429 -> "Demasiados intentos fallidos. Espera unos minutos."
        e is ApiException -> e.message ?: "Error ${e.status}"
        isCertError(e) -> "El certificado no coincide con el del PC emparejado." + detail
        e is javax.net.ssl.SSLException ->
            "No se pudo abrir la conexión segura. Lo más probable: la dirección del enlace no es la de Tailscale (100.…) y el PC la rechaza; mira los avisos de la consola del PC." + detail
        e is java.io.IOException ->
            "Sin conexión con el PC. ¿Tailscale activo en el teléfono y en el PC, y el puerto permitido en el firewall de Windows?" + detail
        else -> e.message ?: e.toString()
    }
}
