package app.goondvr.remote.core

/** What the phone remembers of a channel between two checks, to know what changed while it was not looking. */
data class Snap(val live: Boolean, val seen: Long)

/** A channel that went on air since the last check ([ended] = it already finished, it was only live in between). */
data class Alert(val id: String, val user: String, val ended: Boolean)

fun snapshot(st: State): Map<String, Snap> = st.channels.associate { it.id to Snap(it.live, it.seen) }

fun snapToJson(m: Map<String, Snap>): String = Json.write(m.mapValues { listOf(it.value.live, it.value.seen) })

fun snapFromJson(text: String?): Map<String, Snap>? {
    if (text.isNullOrEmpty()) return null
    return try {
        Json.parse(text).asMap().mapValues { (_, v) ->
            val l = v.asList()
            Snap(l.getOrNull(0) == true, (l.getOrNull(1) as? Number)?.toLong() ?: 0L)
        }
    } catch (e: IllegalArgumentException) {
        null
    }
}

/**
 * Which watched channels went on air since [prev]. Only values the PC sent are compared (never the phone's
 * clock). With no previous snapshot nothing is reported: the first check only learns the situation.
 */
fun alerts(prev: Map<String, Snap>?, st: State, watched: (String) -> Boolean): List<Alert> {
    if (prev == null) return emptyList()
    val out = ArrayList<Alert>()
    for (c in st.channels) {
        if (!watched(c.id)) continue
        val p = prev[c.id]
        when {
            c.live && p?.live != true -> out.add(Alert(c.id, c.user, false))
            !c.live && p != null && !p.live && c.seen > p.seen -> out.add(Alert(c.id, c.user, true))
        }
    }
    return out
}
