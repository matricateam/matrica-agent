package com.example.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import androidx.core.app.NotificationCompat
import androidx.core.app.ServiceCompat
import androidx.core.content.ContextCompat
import com.example.MainActivity
import com.example.R
import com.example.agent.AgentProcessManager
import com.example.data.ResourcesRepository
import com.example.model.AgentOperation
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.launch

/**
 * Dedicated ForegroundService owning the long-running `matrica-agent run-app` tunnel process,
 * partial WakeLock lifecycle, and persistent status notification with a quick "Stop" action.
 */
class AgentForegroundService : Service() {

    private var tunnelGeneration = 0L

    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private lateinit var processManager: AgentProcessManager
    private lateinit var resourcesRepository: ResourcesRepository
    private var wakeLock: PowerManager.WakeLock? = null
    private var stateObserverJob: Job? = null

    override fun onCreate() {
        super.onCreate()
        processManager = AgentProcessManager.getInstance(applicationContext)
        resourcesRepository = ResourcesRepository.getInstance(applicationContext)
        createNotificationChannel()
        observeStateForNotifications()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_START -> {
                // Service commands are serialized on Main. A duplicate must not
                // run the failed-start cleanup for an existing tunnel.
                if (ownsTunnel(processManager.state.value.operation)) return START_NOT_STICKY
                val gatewayUrl = intent.getStringExtra(EXTRA_GATEWAY_URL).orEmpty()
                if (intent.getStringExtra(EXTRA_PROFILE) == processManager.selectedId &&
                    processManager.selectedId.isNotEmpty()) {
                    handleStart(gatewayUrl)
                } else {
                    // Even a stale request arrived through startForegroundService.
                    startAsForeground(buildNotification(AgentOperation.STOPPING, null))
                    ServiceCompat.stopForeground(this, ServiceCompat.STOP_FOREGROUND_REMOVE)
                    stopSelf(startId)
                }
            }
            ACTION_STOP -> {
                handleStop()
            }
            else -> {
                if (processManager.state.value.operation != AgentOperation.RUNNING) {
                    stopSelf()
                }
            }
        }
        return START_NOT_STICKY
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        stateObserverJob?.cancel()
        if (processManager.state.value.operation == AgentOperation.RUNNING) {
            processManager.stopTunnel()
        }
        releaseWakeLock()
        serviceScope.cancel()
        super.onDestroy()
    }

    private fun handleStart(gatewayUrl: String) {
        // Promote immediately to foreground to satisfy Android 10–15 startForegroundService contract.
        val initialNotification = buildNotification(
            operation = AgentOperation.RUNNING,
            gatewayUrl = gatewayUrl
        )
        startAsForeground(initialNotification)
        acquireWakeLock()

        val generation = ++tunnelGeneration
        val resourcesFile = resourcesRepository.getResourcesFileIfNonEmpty()
        val started = processManager.startTunnel(
            gatewayUrl = gatewayUrl,
            resourcesFile = resourcesFile,
            onProcessStopped = {
                serviceScope.launch {
                    if (generation != tunnelGeneration) return@launch
                    releaseWakeLock()
                    ServiceCompat.stopForeground(
                        this@AgentForegroundService,
                        ServiceCompat.STOP_FOREGROUND_REMOVE
                    )
                    stopSelf()
                }
            }
        )

        if (!started) {
            releaseWakeLock()
            ServiceCompat.stopForeground(this, ServiceCompat.STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    private fun handleStop() {
        updateNotification(
            operation = AgentOperation.STOPPING,
            gatewayUrl = processManager.state.value.activeGatewayUrl
        )
        processManager.stopTunnel()
        if (processManager.state.value.operation == AgentOperation.IDLE) {
            releaseWakeLock()
            ServiceCompat.stopForeground(this, ServiceCompat.STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    private fun observeStateForNotifications() {
        stateObserverJob?.cancel()
        stateObserverJob = serviceScope.launch {
            processManager.state.collectLatest { runtime ->
                if (runtime.operation == AgentOperation.RUNNING || runtime.operation == AgentOperation.STOPPING) {
                    updateNotification(runtime.operation, runtime.activeGatewayUrl)
                }
            }
        }
    }

    private fun startAsForeground(notification: Notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            ServiceCompat.startForeground(
                this,
                NOTIFICATION_ID,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE
            )
        } else {
            startForeground(NOTIFICATION_ID, notification)
        }
    }

    private fun updateNotification(operation: AgentOperation, gatewayUrl: String?) {
        val manager = getSystemService(NotificationManager::class.java)
        manager?.notify(NOTIFICATION_ID, buildNotification(operation, gatewayUrl))
    }

    private fun buildNotification(operation: AgentOperation, gatewayUrl: String?): Notification {
        val openAppIntent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        val openAppPendingIntent = PendingIntent.getActivity(
            this,
            0,
            openAppIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val stopIntent = Intent(this, AgentForegroundService::class.java).apply {
            action = ACTION_STOP
        }
        val stopPendingIntent = PendingIntent.getService(
            this,
            1,
            stopIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val stateText = when (operation) {
            AgentOperation.RUNNING -> getString(R.string.notification_text_running)
            AgentOperation.STOPPING -> getString(R.string.notification_text_stopping)
            else -> getString(R.string.notification_text_stopped)
        }
        val contentText = if (!gatewayUrl.isNullOrBlank()) {
            "$stateText • $gatewayUrl"
        } else {
            stateText
        }

        val builder = NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_matrica)
            .setContentTitle(getString(R.string.notification_title))
            .setContentText(contentText)
            .setOngoing(operation == AgentOperation.RUNNING || operation == AgentOperation.STOPPING)
            .setOnlyAlertOnce(true)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .setContentIntent(openAppPendingIntent)

        if (operation == AgentOperation.RUNNING) {
            builder.addAction(
                0,
                getString(R.string.notification_action_stop),
                stopPendingIntent
            )
        }

        return builder.build()
    }

    private fun createNotificationChannel() {
        val manager = getSystemService(NotificationManager::class.java) ?: return
        val channel = NotificationChannel(
            CHANNEL_ID,
            getString(R.string.notification_channel_name),
            NotificationManager.IMPORTANCE_LOW
        ).apply {
            description = getString(R.string.notification_channel_desc)
            setShowBadge(false)
        }
        manager.createNotificationChannel(channel)
    }

    private fun acquireWakeLock() {
        if (wakeLock?.isHeld == true) return
        val powerManager = getSystemService(PowerManager::class.java) ?: return
        wakeLock = powerManager.newWakeLock(
            PowerManager.PARTIAL_WAKE_LOCK,
            WAKELOCK_TAG
        ).apply {
            setReferenceCounted(false)
            acquire()
        }
    }

    private fun releaseWakeLock() {
        wakeLock?.let { lock ->
            if (lock.isHeld) {
                runCatching { lock.release() }
            }
        }
        wakeLock = null
    }

    companion object {
        const val ACTION_START = "com.example.action.START_TUNNEL"
        const val ACTION_STOP = "com.example.action.STOP_TUNNEL"
        private const val EXTRA_PROFILE = "profile_id"
        const val EXTRA_GATEWAY_URL = "extra_gateway_url"

        private const val CHANNEL_ID = "matrica_agent_tunnel_channel"
        private const val NOTIFICATION_ID = 1001
        private const val WAKELOCK_TAG = "MatricaAgent::TunnelWakeLock"

        fun startTunnel(context: Context, gatewayUrl: String, profileId: String) {
            val intent = Intent(context, AgentForegroundService::class.java).apply {
                action = ACTION_START
                putExtra(EXTRA_GATEWAY_URL, gatewayUrl)
                putExtra(EXTRA_PROFILE, profileId)
            }
            ContextCompat.startForegroundService(context, intent)
        }

        fun stopTunnel(context: Context) {
            val intent = Intent(context, AgentForegroundService::class.java).apply {
                action = ACTION_STOP
            }
            context.startService(intent)
        }
    }
}

internal fun ownsTunnel(operation: AgentOperation): Boolean =
    operation == AgentOperation.RUNNING || operation == AgentOperation.STOPPING
