package com.example.agent

import java.util.concurrent.CopyOnWriteArraySet

/**
 * Strips ANSI escape sequences and redacts secrets/tokens before any process output
 * is placed in the in-memory log viewer or status message.
 */
class LogSanitizer {
    private val registeredSecrets = CopyOnWriteArraySet<String>()

    private val pairingCode = Regex("""\b[A-Z0-9]{4}-[A-Z0-9]{4}\b""")
    private val ansiRegex = Regex("""\u001B\[[;?0-9]*[a-zA-Z]""")
    private val bearerRegex = Regex("""(?i)(bearer\s+)([A-Za-z0-9._~+/=-]{8,})""")
    private val keyValueSecretRegex = Regex(
        """(?i)((?:token|secret|password|authorization|credential|api[_-]?key)["']?\s*[:=]\s*["']?)([^\s"',;}{]{6,})"""
    )

    fun registerSecret(secret: String) {
        val trimmed = secret.trim()
        if (trimmed.length >= 6) {
            registeredSecrets.add(trimmed)
        }
    }

    // Pairing is interactive. Never send this line to logs or the completion summary.
    internal fun processOutput(raw: String, onPairingCode: ((String) -> Unit)?): String? {
        val line = ansiRegex.replace(raw, "").trim()
        if (line.startsWith("کد تطبیق:")) {
            val code = line.substringAfter(':').trim()
            if (pairingCode.matches(code)) onPairingCode?.invoke(code)
            return null
        }
        return sanitize(raw)
    }

    fun sanitize(rawLine: String): String {
        var line = ansiRegex.replace(rawLine, "").trimEnd()
        for (secret in registeredSecrets) {
            if (line.contains(secret)) {
                line = line.replace(secret, REDACTED)
            }
        }
        line = bearerRegex.replace(line, "$1$REDACTED")
        line = keyValueSecretRegex.replace(line, "$1$REDACTED")
        return pairingCode.replace(line, REDACTED)
    }

    companion object {
        private const val REDACTED = "[REDACTED]"
    }
}
