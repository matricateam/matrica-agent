package com.example.model

import java.net.URI

enum class AgentOperation {
    IDLE,
    RUNNING,
    STOPPING,
    ENROLLING
}

enum class CredentialState {
    PRESENT,
    EXPIRED,
    UNREADABLE,
    MISSING
}

enum class LogStream {
    STDOUT,
    STDERR,
    SYSTEM
}

data class LogEntry(
    val id: Long,
    val timestamp: String,
    val stream: LogStream,
    val message: String
)

data class DeviceStatus(
    val credentialState: CredentialState = CredentialState.MISSING,
    val nodeId: String? = null,
    val expiresAt: String? = null,
    val configDirPath: String = "",
    val binaryAvailable: Boolean = false
)

data class LocalResource(
    val id: String,
    val url: String,
    val healthPath: String? = null
)

data class PanelService(
    val key: String,
    val id: String,
    val name: String,
    val kind: String,
    val url: String,
    val healthPath: String,
    val message: String,
    val tested: Boolean,
    val pending: Boolean,
    val active: Boolean
)

data class AgentRuntimeState(
    val panelServices: List<PanelService> = emptyList(),
    val panelError: String = "",
    val operation: AgentOperation = AgentOperation.IDLE,
    val status: DeviceStatus = DeviceStatus(),
    val activePairingCode: String? = null,
    val isHeadlessWaiting: Boolean = false,
    val statusMessage: String = "",
    val activeGatewayUrl: String? = null,
    val logs: List<LogEntry> = emptyList()
)

object UrlValidator {
    private val loopbackHosts = setOf("localhost", "127.0.0.1", "::1", "[::1]")

    /**
     * Enforces HTTPS for Control Plane and Gateway URLs.
     * HTTP is permitted strictly for local loopback hosts (localhost / 127.0.0.1 / ::1).
     */
    fun isValidSecureEndpoint(raw: String): Boolean {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return false
        return try {
            val uri = URI(trimmed)
            val scheme = uri.scheme?.lowercase() ?: return false
            val host = uri.host?.lowercase() ?: return false
            if (host.isBlank()) return false
            when (scheme) {
                "https" -> true
                "http" -> host in loopbackHosts
                else -> false
            }
        } catch (_: Exception) {
            false
        }
    }

    fun isValidResourceUrl(raw: String): Boolean {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return false
        return try {
            val uri = URI(trimmed)
            val scheme = uri.scheme?.lowercase() ?: return false
            val host = uri.host ?: return false
            (scheme == "http" || scheme == "https") && host.isNotBlank()
        } catch (_: Exception) {
            false
        }
    }

    fun isValidHealthPath(raw: String?): Boolean {
        if (raw.isNullOrBlank()) return true
        return raw.trim().startsWith("/")
    }
}
