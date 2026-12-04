package app.goondvr.remote.core

/** A PC this phone is paired with. The fingerprint pins its certificate; the token is what the PC gave at pairing. */
data class Pc(val id: String, val name: String, val host: String, val port: Int, val fp: String, val token: String) {
    fun toMap(): Map<String, Any?> = mapOf("id" to id, "name" to name, "host" to host, "port" to port, "fp" to fp, "token" to token)

    companion object {
        fun fromMap(m: Map<String, Any?>) = Pc(m.str("id"), m.str("name"), m.str("host"), m.int("port"), m.str("fp"), m.str("token"))
    }
}

/** What the phone reads from a pairing link: goondvr://pair?h=host&p=port&f=fingerprint&c=code&n=name */
data class PairLink(val host: String, val port: Int, val fp: String, val code: String, val name: String) {
    companion object {
        fun parse(raw: String): PairLink? {
            val text = raw.trim()
            val prefix = "goondvr://pair?"
            if (!text.startsWith(prefix, ignoreCase = true)) return null
            val q = HashMap<String, String>()
            for (part in text.substring(prefix.length).split('&')) {
                val eq = part.indexOf('=')
                if (eq <= 0) continue
                val v = try {
                    java.net.URLDecoder.decode(part.substring(eq + 1), "UTF-8")
                } catch (e: IllegalArgumentException) {
                    return null
                }
                q[part.substring(0, eq)] = v
            }
            val host = q["h"]?.trim().orEmpty()
            val port = q["p"]?.toIntOrNull() ?: return null
            val fp = q["f"]?.lowercase().orEmpty()
            val code = q["c"]?.trim().orEmpty()
            if (host.isEmpty() || host.any { it.isWhitespace() || it == '/' || it == '?' || it == '#' || it == '@' }) return null
            if (port !in 1..65535 || !Regex("[0-9a-f]{64}").matches(fp) || code.isEmpty()) return null
            return PairLink(host, port, fp, code, (q["n"] ?: "").trim().ifEmpty { host })
        }
    }
}

data class Chan(
    val id: String, val user: String, val site: String, val rank: Int, val live: Boolean, val rec: Boolean,
    val paused: Boolean, val auto: Boolean, val wait: Boolean, val viewers: Int, val seen: Long,
    val title: String, val tags: List<String>, val dur: String, val size: String, val det: String,
)

data class Disk(val used: Long, val total: Long, val pct: Double)

data class State(
    val name: String, val version: String, val disk: Disk, val recording: Int, val uptime: Long,
    val presence: String, val channels: List<Chan>,
) {
    val liveCount: Int get() = channels.count { it.live }

    companion object {
        fun parse(j: Any?): State {
            val m = j.asMap()
            val d = m["disk"].asMap()
            return State(
                m.str("name"), m.str("version"), Disk(d.long("used"), d.long("total"), d.dbl("pct")),
                m.int("recording"), m.long("uptime"), m.str("presence"),
                m["channels"].asList().map { c ->
                    val o = c.asMap()
                    Chan(
                        o.str("id"), o.str("user"), o.str("site"), o.int("rank", 3), o.bool("live"), o.bool("rec"),
                        o.bool("paused"), o.bool("auto"), o.bool("wait"), o.int("viewers"), o.long("seen"),
                        o.str("title"), o["tags"].asList().map { it.toString() }, o.str("dur"), o.str("size"), o.str("det"),
                    )
                },
            )
        }
    }
}

data class Choice(val v: String, val l: String)

data class Field(
    val key: String, val label: String, val type: String, val group: String, val help: String,
    val min: Int, val max: Int, val choices: List<Choice>, val value: Any?,
)

data class Form(val title: String, val fields: List<Field>) {
    companion object {
        fun parse(j: Any?): Form {
            val m = j.asMap()
            return Form(
                m.str("title"),
                m["fields"].asList().map { f ->
                    val o = f.asMap()
                    Field(
                        o.str("key"), o.str("label"), o.str("type"), o.str("group"), o.str("help"), o.int("min"), o.int("max"),
                        o["choices"].asList().map { c -> Choice(c.asMap().str("v"), c.asMap().str("l")) }, o["value"],
                    )
                },
            )
        }
    }
}
