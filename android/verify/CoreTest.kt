// Check of the logic of the app (no Android needed), run against a real goondvr on this computer:
//   1. start goondvr (e.g. `goondvr --port 18086`) in an empty folder;
//   2. compile this file together with app/src/main/kotlin/app/goondvr/remote/core/*.kt with kotlinc;
//   3. run `java -cp <out>:<kotlin-stdlib.jar> CoreTestKt 18086 18444` (web port, mobile port).
// It turns the mobile access on, pairs, adds/pauses/removes channels, saves settings and revokes the phone.
import app.goondvr.remote.core.*
import java.net.HttpURLConnection
import java.net.URL
import java.net.URLEncoder

var failed = 0
fun check(name: String, ok: Boolean, extra: String = "") {
    println((if (ok) "ok   " else "FAIL ") + name + (if (!ok && extra.isNotEmpty()) "  -> $extra" else ""))
    if (!ok) failed++
}

fun panel(web: Int, method: String, path: String, form: String = ""): Map<String, Any?> {
    val c = URL("http://127.0.0.1:$web$path").openConnection() as HttpURLConnection
    c.requestMethod = method
    c.setRequestProperty("X-Requested-With", "goondvr")
    if (form.isNotEmpty()) {
        c.doOutput = true
        c.setRequestProperty("Content-Type", "application/x-www-form-urlencoded")
        c.outputStream.use { it.write(form.toByteArray()) }
    }
    return Json.parse(c.inputStream.readBytes().toString(Charsets.UTF_8)).asMap()
}

inline fun <reified E : Throwable> throws(name: String, f: () -> Unit) {
    try { f(); check(name, false, "no exception") } catch (e: Throwable) { check(name, e is E, e.toString()) }
}

fun main(args: Array<String>) {
    val web = args[0].toInt()
    // --- JSON
    val j = Json.parse("""{"a":[1,2.5,-3e2,true,false,null,"x\né\"\\"],"b":{"c":{}},"d":[]}""").asMap()
    check("json parse", j["a"].asList().size == 7 && j["a"].asList()[0] == 1L && j["a"].asList()[1] == 2.5 && j["a"].asList()[2] == -300.0)
    check("json escapes", j["a"].asList()[6] == "x\né\"\\")
    val rt = Json.parse(Json.write(mapOf("t" to "li\"ne\n\u0001", "n" to listOf(1, 2L, true, null), "m" to mapOf("k" to 1.5))))
    check("json roundtrip", Json.write(rt) == """{"t":"li\"ne\n\u0001","n":[1,2,true,null],"m":{"k":1.5}}""", Json.write(rt))
    for (bad in listOf("", "{", "[1,]", "{\"a\":}", "nul", "\"abc", "{\"a\":1} x", "[" .repeat(100) + "]".repeat(100), "\"\u0001\"", "01x")) {
        throws<IllegalArgumentException>("json rejects <" + bad.take(12) + ">") { Json.parse(bad) }
    }
    // --- pairing link
    val fp = "a".repeat(64)
    val l = PairLink.parse("goondvr://pair?h=100.64.1.2&p=8443&f=$fp&c=ABCD-EFGH&n=Mi+PC%20%C3%B1")
    check("link ok", l == PairLink("100.64.1.2", 8443, fp, "ABCD-EFGH", "Mi PC ñ"), l.toString())
    check("link trims spaces", PairLink.parse("  goondvr://pair?h=h&p=1&f=$fp&c=c \n")?.host == "h")
    check("link name defaults to host", PairLink.parse("goondvr://pair?h=pc&p=1&f=$fp&c=c")?.name == "pc")
    for (bad in listOf("http://x", "goondvr://pair?h=x&p=0&f=$fp&c=c", "goondvr://pair?h=x&p=70000&f=$fp&c=c", "goondvr://pair?h=x&p=1&f=zz&c=c",
        "goondvr://pair?h=x&p=1&f=$fp", "goondvr://pair?p=1&f=$fp&c=c", "goondvr://pair?h=a/b&p=1&f=$fp&c=c", "goondvr://pair?h=a@b&p=1&f=$fp&c=c", "goondvr://pair?h=x&p=1&f=$fp&c=%zz")) {
        check("link rejects <" + bad.take(40) + ">", PairLink.parse(bad) == null)
    }
    // --- alerts
    fun ch(id: String, live: Boolean, seen: Long) = Chan(id, id, "chaturbate", 1, live, false, false, true, false, 0, seen, "", listOf(), "", "", "")
    fun st(vararg c: Chan) = State("pc", "v", Disk(0, 0, 0.0), 0, 0, "", c.toList())
    val before = snapshot(st(ch("a", false, 10), ch("b", true, 20), ch("c", false, 30), ch("d", false, 0)))
    val now = st(ch("a", true, 50), ch("b", true, 60), ch("c", false, 40), ch("d", false, 0), ch("e", true, 5))
    val all = alerts(before, now) { true }
    check("alert: went live", all.any { it.id == "a" && !it.ended })
    check("alert: new channel already live", all.any { it.id == "e" })
    check("alert: still live is quiet", all.none { it.id == "b" })
    check("alert: live and over in between", all.any { it.id == "c" && it.ended })
    check("alert: never seen is quiet", all.none { it.id == "d" })
    check("alert: only watched", alerts(before, now) { it == "a" }.map { it.id } == listOf("a"))
    check("alert: first check is silent", alerts(null, now) { true }.isEmpty())
    check("snapshot roundtrip", snapFromJson(snapToJson(before)) == before)
    check("snapshot garbage -> null", snapFromJson("{not json") == null && snapFromJson("") == null && snapFromJson(null) == null)

    // --- against the real program
    val mport = args[1].toInt()
    panel(web, "POST", "/api/mobile/settings", "enabled=true&port=$mport&allow=tailscale&name=${URLEncoder.encode("PC de prueba", "UTF-8")}")
    val p = panel(web, "POST", "/api/mobile/pair", "host=127.0.0.1")
    val link = PairLink.parse(p["link"] as String)!!
    check("server link parses", link.port == mport && link.host == "127.0.0.1")
    val anon = Api(link.host, link.port, link.fp, null)
    throws<ApiException>("pair with a wrong code is refused") { anon.pair("WRONG-CODE", "x") }
    val wrongPin = Api(link.host, link.port, "b".repeat(64), null)
    throws<javax.net.ssl.SSLException>("a different certificate is rejected") { wrongPin.pair(link.code, "x") }
    val paired = anon.pair(link.code, "Pixel <b>de</b> prueba")
    check("pair gives a token and the PC name", paired.token.length >= 40 && paired.name == "PC de prueba", paired.name)
    throws<ApiException>("the code works once") { anon.pair(link.code, "again") }
    val pc = Pc("1", paired.name, link.host, link.port, link.fp, paired.token)
    check("pc roundtrip", Pc.fromMap(Json.parse(Json.write(pc.toMap())).asMap()) == pc)
    val api = Api(pc)
    var s = api.state()
    check("state header", s.name == "PC de prueba" && s.version.isNotEmpty() && s.channels.isEmpty(), s.toString())
    val (added, errs) = api.add("kt_one, kt_two", "chaturbate")
    check("add two channels", added == 2 && errs.isEmpty(), "$added $errs")
    val (a2, e2) = api.add("kt_one", "chaturbate")
    check("add a duplicate reports the error", a2 == 0 && e2.isNotEmpty(), "$a2 $e2")
    s = api.state()
    check("state lists them", s.channels.map { it.id }.toSet() == setOf("chaturbate__kt_one", "chaturbate__kt_two"), s.channels.map { it.id }.toString())
    val id = "chaturbate__kt_one"
    api.action(id, "pause")
    check("pause shows in state", api.state().channels.first { it.id == id }.paused)
    api.action(id, "resume")
    check("resume shows in state", !api.state().channels.first { it.id == id }.paused)
    val f = api.form(Api.channelSettings(id))
    check("channel form has fields", f.fields.size > 5 && f.fields.any { it.key == "resolution" && it.choices.isNotEmpty() }, f.fields.map { it.key }.toString())
    api.save(Api.channelSettings(id), mapOf("resolution" to "720", "auto_record" to true))
    val f2 = api.form(Api.channelSettings(id))
    check("channel settings saved", f2.fields.first { it.key == "resolution" }.value == "720" && f2.fields.first { it.key == "auto_record" }.value == true)
    throws<ApiException>("bad setting is refused") { api.save(Api.channelSettings(id), mapOf("resolution" to "999999")) }
    val g = api.form(Api.GLOBAL)
    check("global form has fields", g.fields.isNotEmpty(), g.fields.size.toString())
    throws<ApiException>("unknown channel action is refused") { api.action("chaturbate__nobody", "pause") }
    // no internet in the sandbox: the picture can only be "not found", the call must fail cleanly
    throws<ApiException>("thumb without internet fails cleanly") { api.thumb(id, true, null) }
    api.action(id, "remove")
    api.action("chaturbate__kt_two", "remove")
    check("removed", api.state().channels.isEmpty())
    val dev = panel(web, "GET", "/api/mobile")["mobile"].asMap()["devices"].asList()
    check("the panel lists the phone", dev.size == 1 && dev[0].asMap().str("name").contains("Pixel"), dev.toString())
    panel(web, "POST", "/api/mobile/revoke/" + dev[0].asMap().str("id"))
    throws<ApiException>("a revoked token is refused") { api.state() }
    try { api.state() } catch (e: ApiException) { check("revoked gives 401", e.status == 401, e.status.toString()) }
    println(if (failed == 0) "ALL OK" else "$failed FAILED")
    System.exit(if (failed == 0) 0 else 1)
}
