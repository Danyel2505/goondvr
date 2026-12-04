package app.goondvr.remote

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.util.LruCache
import app.goondvr.remote.core.Api
import app.goondvr.remote.core.Chan

/**
 * Pictures of the channels of one PC. A picture is asked for only when its row is drawn on screen and it is
 * older than [LIVE_MS] (on air) or [IDLE_MS] (off air); the PC answers "not changed" when it is the same one.
 */
class Thumbs(private val changed: () -> Unit) {
    private class Entry(val bmp: Bitmap?, val etag: String, val at: Long)

    private val cache = LruCache<String, Entry>(80)
    private val busy = HashSet<String>() // main thread only
    private val main = Handler(Looper.getMainLooper())

    fun get(api: Api, c: Chan): Bitmap? {
        val old = cache.get(c.id)
        val ttl = if (c.live) LIVE_MS else IDLE_MS
        if ((old == null || SystemClock.elapsedRealtime() - old.at > ttl) && busy.add(c.id)) {
            Io.pool.execute {
                var next = Entry(old?.bmp, old?.etag ?: "", SystemClock.elapsedRealtime()) // on failure keep the old picture
                try {
                    val t = api.thumb(c.id, c.live, old?.etag)
                    if (t != null) next = Entry(decode(t.bytes), t.etag, SystemClock.elapsedRealtime())
                } catch (e: Exception) {
                    // no picture now (PC busy, no preview): it is asked again after the wait
                }
                main.post {
                    cache.put(c.id, next)
                    busy.remove(c.id)
                    if (next.bmp !== old?.bmp) changed()
                }
            }
        }
        return old?.bmp
    }

    private fun decode(b: ByteArray): Bitmap? {
        val o = BitmapFactory.Options()
        o.inJustDecodeBounds = true
        BitmapFactory.decodeByteArray(b, 0, b.size, o)
        var s = 1
        while (o.outWidth / (s * 2) >= 360) s *= 2
        val o2 = BitmapFactory.Options()
        o2.inSampleSize = s
        return BitmapFactory.decodeByteArray(b, 0, b.size, o2)
    }

    companion object {
        const val LIVE_MS = 6_000L
        const val IDLE_MS = 600_000L
    }
}
