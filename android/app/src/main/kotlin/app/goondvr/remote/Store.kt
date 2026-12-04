package app.goondvr.remote

import android.content.Context
import android.content.SharedPreferences
import app.goondvr.remote.core.Json
import app.goondvr.remote.core.Pc
import app.goondvr.remote.core.Snap
import app.goondvr.remote.core.asList
import app.goondvr.remote.core.asMap
import app.goondvr.remote.core.snapFromJson
import app.goondvr.remote.core.snapToJson

/**
 * What the phone keeps: the paired PCs (with their tokens), the alert choices and the last picture of each PC.
 * It lives in the private storage of the app (no backups, no access for other apps).
 * shortcut: tokens are not encrypted with the Android Keystore; encrypt them if the phone is shared or rooted.
 */
class Store(ctx: Context) {
    private val p: SharedPreferences = ctx.applicationContext.getSharedPreferences("goondvr", Context.MODE_PRIVATE)

    fun pcs(): List<Pc> = try {
        Json.parse(p.getString("pcs", null) ?: "[]").asList().map { Pc.fromMap(it.asMap()) }
    } catch (e: IllegalArgumentException) {
        emptyList()
    }

    private fun savePcs(l: List<Pc>) {
        p.edit().putString("pcs", Json.write(l.map { it.toMap() })).apply()
    }

    /** Adds a PC, or replaces the one with the same id (pairing again with the same PC). */
    fun add(pc: Pc) = savePcs(pcs().filter { it.id != pc.id } + pc)

    fun forget(id: String) {
        savePcs(pcs().filter { it.id != id })
        p.edit().remove("mode:$id").remove("watch:$id").remove("snap:$id").apply()
    }

    /** Alerts for a PC: 0 none, 1 only the chosen channels, 2 every channel. */
    fun mode(id: String): Int = p.getInt("mode:$id", 0)

    fun setMode(id: String, m: Int) {
        // the first check after a change only learns what is on air, it does not alert
        p.edit().putInt("mode:$id", m).remove("snap:$id").apply()
    }

    fun watched(id: String): Set<String> = HashSet(p.getStringSet("watch:$id", emptySet()) ?: emptySet())

    fun setWatch(id: String, channel: String, on: Boolean) {
        val s = watched(id).toMutableSet()
        if (on) s.add(channel) else s.remove(channel)
        p.edit().putStringSet("watch:$id", s).apply()
    }

    fun snap(id: String): Map<String, Snap>? = snapFromJson(p.getString("snap:$id", null))

    fun saveSnap(id: String, m: Map<String, Snap>) {
        p.edit().putString("snap:$id", snapToJson(m)).apply()
    }
}
