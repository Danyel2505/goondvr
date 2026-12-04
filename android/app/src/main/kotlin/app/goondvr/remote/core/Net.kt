package app.goondvr.remote.core

import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.net.URL
import java.net.URLEncoder
import java.security.MessageDigest
import java.security.SecureRandom
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import javax.net.ssl.HostnameVerifier
import javax.net.ssl.HttpsURLConnection
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocketFactory
import javax.net.ssl.TrustManager
import javax.net.ssl.X509TrustManager

class ApiException(val status: Int, message: String) : Exception(message)

class Thumb(val bytes: ByteArray, val etag: String)

class Paired(val token: String, val name: String)

/**
 * The connection to one PC. It trusts a single certificate, the one whose SHA-256 print came in the pairing
 * link, and nothing else: the name in the certificate and the phone's list of authorities do not matter.
 */
class Api(private val host: String, private val port: Int, fp: String, private val token: String?) {
    constructor(pc: Pc) : this(pc.host, pc.port, pc.fp, pc.token)

    private val socketFactory: SSLSocketFactory = pinned(fp)

    private fun open(method: String, path: String): HttpsURLConnection {
        val h = if (host.contains(':') && !host.startsWith("[")) "[$host]" else host
        val c = URL("https://$h:$port$path").openConnection() as HttpsURLConnection
        c.sslSocketFactory = socketFactory
        c.hostnameVerifier = HostnameVerifier { _, _ -> true } // the pinned certificate is the proof, not the name
        c.requestMethod = method
        c.connectTimeout = 8000
        c.readTimeout = 15000
        c.useCaches = false
        c.instanceFollowRedirects = false
        c.setRequestProperty("Accept", "application/json")
        if (token != null) c.setRequestProperty("Authorization", "Bearer $token")
        return c
    }

    private class Reply(val status: Int, val body: ByteArray, val etag: String?)

    private fun send(method: String, path: String, body: Any? = null, etag: String? = null): Reply {
        val c = open(method, path)
        try {
            if (etag != null) c.setRequestProperty("If-None-Match", etag)
            if (body != null) {
                val data = Json.write(body).toByteArray(Charsets.UTF_8)
                c.doOutput = true
                c.setRequestProperty("Content-Type", "application/json")
                c.setFixedLengthStreamingMode(data.size)
                c.outputStream.use { it.write(data) }
            }
            val status = c.responseCode
            val stream = if (status in 200..399) c.inputStream else c.errorStream
            val bytes = if (stream == null) ByteArray(0) else readLimited(stream, 8 shl 20)
            val tag = c.getHeaderField("ETag")
            if (status in 200..299 || status == 304) return Reply(status, bytes, tag)
            val msg = try {
                Json.parse(String(bytes, Charsets.UTF_8)).asMap().str("error")
            } catch (e: IllegalArgumentException) {
                ""
            }
            throw ApiException(status, msg.ifEmpty { "error $status" })
        } finally {
            c.disconnect()
        }
    }

    private fun json(r: Reply): Any? = Json.parse(String(r.body, Charsets.UTF_8))

    /** Trades the one-time code for a token. Call it on an Api without token. */
    fun pair(code: String, deviceName: String): Paired {
        val m = json(send("POST", "/api/v1/pair", mapOf("code" to code, "name" to deviceName))).asMap()
        val t = m.str("token")
        if (t.isEmpty()) throw ApiException(500, "the PC did not give a token")
        return Paired(t, m.str("name"))
    }

    fun state(): State = State.parse(json(send("GET", "/api/v1/state")))

    /** The picture of a channel; null when it is the same as the one with [etag] (nothing to download). */
    fun thumb(id: String, live: Boolean, etag: String?): Thumb? {
        val r = send("GET", "/api/v1/thumb/" + enc(id) + "?live=" + (if (live) "1" else "0"), etag = etag)
        if (r.status == 304) return null
        return Thumb(r.body, r.etag ?: "")
    }

    /** "pause", "resume" or "remove". */
    fun action(id: String, action: String) {
        send("POST", "/api/v1/channel/" + enc(id) + "/" + action)
    }

    /** Adds channels (names separated by commas); returns how many were added and what failed. */
    fun add(names: String, site: String): Pair<Int, List<String>> {
        return try {
            val m = json(send("POST", "/api/v1/channels", mapOf("username" to names, "site" to site))).asMap()
            Pair(m.int("added"), m["errors"].asList().map { it.toString() })
        } catch (e: ApiException) {
            if (e.status == 400) Pair(0, listOf(e.message ?: "")) else throw e
        }
    }

    fun form(path: String): Form = Form.parse(json(send("GET", path)))

    fun save(path: String, values: Map<String, Any?>) {
        send("POST", path, values)
    }

    companion object {
        const val GLOBAL = "/api/v1/settings"
        fun channelSettings(id: String) = "/api/v1/channel/" + enc(id) + "/settings"
        private fun enc(s: String) = URLEncoder.encode(s, "UTF-8")

        fun fingerprint(der: ByteArray): String =
            MessageDigest.getInstance("SHA-256").digest(der).joinToString("") { (it.toInt() and 0xff).toString(16).padStart(2, '0') }

        fun pinned(fp: String): SSLSocketFactory {
            val want = fp.lowercase()
            val tm = object : X509TrustManager {
                override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {
                    throw CertificateException("no client certificates")
                }

                override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {
                    if (chain.isEmpty()) throw CertificateException("the PC sent no certificate")
                    val got = fingerprint(chain[0].encoded)
                    if (!MessageDigest.isEqual(got.toByteArray(), want.toByteArray())) {
                        throw CertificateException("this is not the PC that was paired (its certificate is different)")
                    }
                }

                override fun getAcceptedIssuers(): Array<X509Certificate> = arrayOf()
            }
            val ctx = SSLContext.getInstance("TLS")
            ctx.init(null, arrayOf<TrustManager>(tm), SecureRandom())
            return ctx.socketFactory
        }

        private fun readLimited(s: InputStream, max: Int): ByteArray {
            val out = ByteArrayOutputStream()
            val buf = ByteArray(8192)
            while (true) {
                val n = s.read(buf)
                if (n < 0) break
                out.write(buf, 0, n)
                if (out.size() > max) throw ApiException(502, "the answer is too big")
            }
            return out.toByteArray()
        }
    }
}
