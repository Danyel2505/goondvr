package app.goondvr.remote

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.job.JobInfo
import android.app.job.JobParameters
import android.app.job.JobScheduler
import android.app.job.JobService
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import app.goondvr.remote.core.Alert
import app.goondvr.remote.core.Api
import app.goondvr.remote.core.Pc
import app.goondvr.remote.core.alerts
import app.goondvr.remote.core.snapshot
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors

/** The few background threads of the app (network calls and pictures). */
object Io {
    val pool: ExecutorService = Executors.newFixedThreadPool(3)
}

/**
 * Looks at the PCs that have alerts turned on, about every 15 minutes (the shortest period Android allows for
 * a job), and notifies the channels that went on air. No server of anyone in the middle and no service running
 * all day: the phone asks and the PC answers.
 */
class Poll : JobService() {
    @Volatile
    private var cancelled = false

    override fun onStartJob(params: JobParameters): Boolean {
        cancelled = false
        Io.pool.execute {
            try {
                look()
            } catch (e: Exception) {
                // a failed check must never crash the job: the next period tries again
            }
            jobFinished(params, false)
        }
        return true
    }

    override fun onStopJob(params: JobParameters): Boolean {
        cancelled = true
        return true
    }

    private fun look() {
        val store = Store(applicationContext)
        for (pc in store.pcs()) {
            if (cancelled) return
            val mode = store.mode(pc.id)
            if (mode == 0) continue
            val st = try {
                Api(pc).state()
            } catch (e: Exception) {
                continue // PC off or Tailscale off: nothing to say, try again next time
            }
            val watched = store.watched(pc.id)
            val found = alerts(store.snap(pc.id), st) { mode == 2 || it in watched }
            store.saveSnap(pc.id, snapshot(st))
            for (a in found) show(applicationContext, pc, a)
        }
    }

    companion object {
        private const val ID = 7
        private const val CHANNEL = "live"

        /** Schedules the check when some PC has alerts on, cancels it when none has. */
        fun sync(ctx: Context, store: Store) {
            val js = ctx.getSystemService(JobScheduler::class.java)
            if (store.pcs().none { store.mode(it.id) != 0 }) {
                js.cancel(ID)
                return
            }
            if (js.getPendingJob(ID) != null) return
            js.schedule(
                JobInfo.Builder(ID, ComponentName(ctx, Poll::class.java))
                    .setPeriodic(15 * 60 * 1000L)
                    .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
                    .setPersisted(true)
                    .build(),
            )
        }

        private fun show(ctx: Context, pc: Pc, a: Alert) {
            val nm = ctx.getSystemService(NotificationManager::class.java)
            nm.createNotificationChannel(NotificationChannel(CHANNEL, "Canales en vivo", NotificationManager.IMPORTANCE_DEFAULT))
            val open = Intent(ctx, MainActivity::class.java)
                .putExtra("pc", pc.id)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP)
            val key = (pc.id + a.id).hashCode()
            val pi = PendingIntent.getActivity(ctx, key, open, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
            val title = a.user + if (a.ended) " estuvo en vivo hace un momento" else " está en vivo"
            val n = Notification.Builder(ctx, CHANNEL)
                .setSmallIcon(R.drawable.ic_notify)
                .setContentTitle(title)
                .setContentText(pc.name)
                .setContentIntent(pi)
                .setAutoCancel(true)
                .build()
            nm.notify(key, n)
        }
    }
}
