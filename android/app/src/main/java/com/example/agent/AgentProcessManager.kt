package com.example.agent

import android.content.Context
import android.os.Build
import com.example.model.AgentOperation
import com.example.model.AgentRuntimeState
import com.example.model.CredentialState
import com.example.model.DeviceStatus
import com.example.model.LogEntry
import com.example.model.LogStream
import com.example.model.UrlValidator
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.withContext
import org.json.JSONObject
import java.io.BufferedReader
import java.io.File
import java.io.InputStreamReader
import java.nio.charset.StandardCharsets
import java.text.SimpleDateFormat
import java.time.Instant
import java.util.Date
import java.util.Locale
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong

/**
 * Single source of truth managing invocations of the bundled arm64 Go binary (`libmatrica_agent.so`).
 *
 * Security invariants:
 * - State is strictly stored inside `File(context.filesDir, "matrica-agent")` (`0700`).
 * - Enrollment/recovery tokens are NEVER passed as CLI arguments or environment variables;
 *   they are written to `stdin` and `stdin` is closed immediately.
 * - Panel frames bypass logging. Diagnostic lines pass through [LogSanitizer] before logging.
 */
class AgentProcessManager private constructor(context: Context) {

    private val appContext = context.applicationContext
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val operationMutex = Mutex()
    private val sanitizer = LogSanitizer()
    private val logIdGen = AtomicLong(0L)

    val configDir: File = File(appContext.filesDir, CONFIG_DIR_NAME).apply {
        ensurePrivateDir(this)
    }

    val binaryFile: File
        get() = File(appContext.applicationInfo.nativeLibraryDir, BINARY_NAME)

    private val credentialFile: File
        get() = File(configDir, CREDENTIAL_FILE_NAME)

    private val _state = MutableStateFlow(
        AgentRuntimeState(
            status = DeviceStatus(
                configDirPath = configDir.absolutePath,
                binaryAvailable = isBinaryAvailable()
            )
        )
    )
    val state: StateFlow<AgentRuntimeState> = _state.asStateFlow()

    @Volatile
    private var activeTunnelProcess: Process? = null

    @Volatile
    private var activeEnrollProcess: Process? = null

    @Volatile
    private var panelChannel: PanelChannel? = null

    private var tunnelMonitorJob: Job? = null

    private val pairingCodeRegex = Regex("""\b([A-Z0-9]{4}-[A-Z0-9]{4})\b""")
    private val nodeIdLineRegex = Regex("""(?i)(?:node[_\s-]*id|node)\s*[:=]\s*([A-Za-z0-9._-]+)""")
    private val expiresLineRegex = Regex("""(?i)(?:expires(?:_at|\s+at)?|expiry)\s*[:=]\s*([0-9T:Z.+ -]+)""")

    fun isBinaryAvailable(): Boolean {
        val file = binaryFile
        return file.exists() && file.canExecute()
    }

    fun hasLocalCredential(): Boolean = credentialFile.exists() && credentialFile.length() > 0L

    fun clearLogs() {
        _state.update { it.copy(logs = emptyList()) }
    }

    /**
     * Runs `status --config-dir <DIR>` when the native binary is present, and combines it with
     * non-secret metadata from local `credential.json`.
     */
    suspend fun refreshStatus(preserveMessage: Boolean = false): DeviceStatus = withContext(Dispatchers.IO) {
        ensurePrivateDir(configDir)
        val binaryReady = isBinaryAvailable()
        val localMeta = inspectLocalCredentialFile()

        if (!binaryReady) {
            val status = DeviceStatus(
                credentialState = localMeta.credentialState,
                nodeId = localMeta.nodeId,
                expiresAt = localMeta.expiresAt,
                configDirPath = configDir.absolutePath,
                binaryAvailable = false
            )
            _state.update { current ->
                current.copy(
                    status = status,
                    statusMessage = current.statusMessage.ifBlank {
                        "فایل اجرایی بومی libmatrica_agent.so در بسته یافت نشد."
                    }
                )
            }
            return@withContext status
        }

        try {
            val process = startProcess(listOf("status", "--config-dir", configDir.absolutePath))
            // Close stdin immediately since `status` needs no input.
            runCatching { process.outputStream.close() }

            val outputLines = mutableListOf<String>()
            val stdoutJob = launch {
                readStream(process.inputStream, LogStream.STDOUT) { sanitized ->
                    synchronized(outputLines) { outputLines.add(sanitized) }
                }
            }
            val stderrJob = launch {
                readStream(process.errorStream, LogStream.STDERR) { sanitized ->
                    synchronized(outputLines) { outputLines.add(sanitized) }
                }
            }

            val finished = process.waitFor(STATUS_TIMEOUT_SECONDS, TimeUnit.SECONDS)
            if (!finished) {
                process.destroyForcibly()
                appendLog(LogStream.SYSTEM, "مهلت اجرای فرمان status به پایان رسید.")
            }
            stdoutJob.join()
            stderrJob.join()

            val exitCode = if (finished) process.exitValue() else -1
            val combined = outputLines.joinToString("\n").trim()
            val parsedNode = extractNodeId(combined) ?: localMeta.nodeId
            val parsedExpiry = extractExpiry(combined) ?: localMeta.expiresAt
            val credState = determineCredentialState(
                combinedOutput = combined,
                exitCode = exitCode,
                localMeta = localMeta
            )

            val updatedStatus = DeviceStatus(
                credentialState = credState,
                nodeId = parsedNode,
                expiresAt = parsedExpiry,
                configDirPath = configDir.absolutePath,
                binaryAvailable = true
            )
            _state.update { current ->
                current.copy(
                    status = updatedStatus,
                    statusMessage = if (preserveMessage && current.statusMessage.isNotBlank()) {
                        current.statusMessage
                    } else {
                        combined.ifBlank {
                            if (exitCode == 0) "وضعیت دستگاه به‌روزرسانی شد." else "خروجی status با کد $exitCode پایان یافت."
                        }
                    }
                )
            }
            updatedStatus
        } catch (e: Exception) {
            val fallback = DeviceStatus(
                credentialState = localMeta.credentialState,
                nodeId = localMeta.nodeId,
                expiresAt = localMeta.expiresAt,
                configDirPath = configDir.absolutePath,
                binaryAvailable = binaryReady
            )
            val errMsg = sanitizer.sanitize("خطا در اجرای status: ${e.message ?: "نامشخص"}")
            appendLog(LogStream.SYSTEM, errMsg)
            _state.update { it.copy(status = fallback, statusMessage = errMsg) }
            fallback
        }
    }

    /**
     * Wraps `enroll --config-dir <DIR> --control <HTTPS_URL>`.
     * Passes the one-time token strictly via stdin and closes stdin immediately.
     */
    suspend fun enrollWithToken(controlUrl: String, token: String): Result<String> = withContext(Dispatchers.IO) {
        val cleanUrl = controlUrl.trim()
        val cleanToken = token.trim()

        if (!UrlValidator.isValidSecureEndpoint(cleanUrl)) {
            return@withContext Result.failure(
                IllegalArgumentException("نشانی Control Plane باید HTTPS باشد (فقط localhost/127.0.0.1 با HTTP مجاز است).")
            )
        }
        if (cleanToken.isEmpty()) {
            return@withContext Result.failure(IllegalArgumentException("توکن ثبت الزامی است."))
        }
        if (!isBinaryAvailable()) {
            return@withContext Result.failure(IllegalStateException("فایل اجرایی بومی libmatrica_agent.so یافت نشد."))
        }
        if (hasLocalCredential()) {
            val msg = "این دستگاه قبلاً ثبت شده است. برای اعتبار تازه از بازیابی استفاده کنید."
            _state.update { it.copy(statusMessage = msg) }
            return@withContext Result.failure(IllegalStateException(msg))
        }
        if (!operationMutex.tryLock()) {
            return@withContext Result.failure(IllegalStateException("یک عملیات دیگر در حال اجرا است."))
        }

        // Register token with sanitizer so it can never appear in logs even if echoed on error.
        sanitizer.registerSecret(cleanToken)

        try {
            if (_state.value.operation != AgentOperation.IDLE) {
                return@withContext Result.failure(IllegalStateException("Agent در وضعیت آماده نیست."))
            }
            ensurePrivateDir(configDir)
            _state.update {
                it.copy(
                    operation = AgentOperation.ENROLLING,
                    activePairingCode = null,
                    isHeadlessWaiting = false,
                    statusMessage = "در حال ثبت دستگاه با توکن…"
                )
            }
            appendLog(LogStream.SYSTEM, "شروع enroll با نشانی $cleanUrl (توکن از طریق stdin ارسال می‌شود)")

            val process = startProcess(
                buildList {
                    add("enroll")
                    add("--config-dir"); add(configDir.absolutePath)
                    add("--control"); add(cleanUrl)
                    deviceHostname()?.let { add("--hostname"); add(it) }
                }
            )
            activeEnrollProcess = process

            // Write token to stdin and close stdin immediately.
            writeSecretToStdinAndClose(process, cleanToken)

            val captured = mutableListOf<String>()
            val outJob = launch {
                readStream(process.inputStream, LogStream.STDOUT) { line ->
                    synchronized(captured) { captured.add(line) }
                }
            }
            val errJob = launch {
                readStream(process.errorStream, LogStream.STDERR) { line ->
                    synchronized(captured) { captured.add(line) }
                }
            }

            val finished = process.waitFor(ENROLL_TIMEOUT_SECONDS, TimeUnit.SECONDS)
            if (!finished) {
                process.destroyForcibly()
            }
            outJob.join()
            errJob.join()

            val exitCode = if (finished) process.exitValue() else -1
            val summary = captured.lastOrNull().orEmpty()
            val message = when {
                !finished -> "مهلت عملیات ثبت به پایان رسید."
                exitCode == 0 -> summary.ifBlank { "ثبت دستگاه با موفقیت انجام شد." }
                else -> summary.ifBlank { "ثبت دستگاه ناموفق بود (کد خروج: $exitCode)." }
            }

            _state.update {
                it.copy(
                    operation = AgentOperation.IDLE,
                    statusMessage = message
                )
            }
            refreshStatus(preserveMessage = true)

            if (exitCode == 0) Result.success(message) else Result.failure(IllegalStateException(message))
        } catch (e: Exception) {
            val errMsg = sanitizer.sanitize("خطا در ثبت دستگاه: ${e.message ?: "نامشخص"}")
            appendLog(LogStream.SYSTEM, errMsg)
            _state.update { it.copy(operation = AgentOperation.IDLE, statusMessage = errMsg) }
            Result.failure(e)
        } finally {
            activeEnrollProcess = null
            operationMutex.unlock()
        }
    }

    /**
     * Wraps `enroll --config-dir <DIR> --control <HTTPS_URL> --approval headless`.
     * Streams stdout live, extracts pairing code (e.g. `ECRZ-VFDV`), and waits via SSE for approval.
     */
    suspend fun enrollHeadless(controlUrl: String): Result<String> = withContext(Dispatchers.IO) {
        val cleanUrl = controlUrl.trim()

        if (!UrlValidator.isValidSecureEndpoint(cleanUrl)) {
            return@withContext Result.failure(
                IllegalArgumentException("نشانی Control Plane باید HTTPS باشد (فقط localhost/127.0.0.1 با HTTP مجاز است).")
            )
        }
        if (!isBinaryAvailable()) {
            return@withContext Result.failure(IllegalStateException("فایل اجرایی بومی libmatrica_agent.so یافت نشد."))
        }
        if (hasLocalCredential()) {
            val msg = "این دستگاه قبلاً ثبت شده است. برای اعتبار تازه از بازیابی استفاده کنید."
            _state.update { it.copy(statusMessage = msg) }
            return@withContext Result.failure(IllegalStateException(msg))
        }
        if (!operationMutex.tryLock()) {
            return@withContext Result.failure(IllegalStateException("یک عملیات دیگر در حال اجرا است."))
        }

        try {
            if (_state.value.operation != AgentOperation.IDLE) {
                return@withContext Result.failure(IllegalStateException("Agent در وضعیت آماده نیست."))
            }
            ensurePrivateDir(configDir)
            _state.update {
                it.copy(
                    operation = AgentOperation.ENROLLING,
                    activePairingCode = null,
                    isHeadlessWaiting = true,
                    statusMessage = "در حال دریافت کد تطبیق از Control Plane…"
                )
            }
            appendLog(LogStream.SYSTEM, "شروع ثبت Headless با نشانی $cleanUrl")

            val process = startProcess(
                buildList {
                    add("enroll")
                    add("--config-dir"); add(configDir.absolutePath)
                    add("--control"); add(cleanUrl)
                    add("--approval"); add("headless")
                    deviceHostname()?.let { add("--hostname"); add(it) }
                }
            )
            activeEnrollProcess = process
            runCatching { process.outputStream.close() }

            val captured = mutableListOf<String>()
            val outJob = launch {
                readStream(process.inputStream, LogStream.STDOUT) { line ->
                    synchronized(captured) { captured.add(line) }
                    val codeMatch = pairingCodeRegex.find(line)
                    if (codeMatch != null) {
                        val code = codeMatch.groupValues[1]
                        _state.update { current ->
                            current.copy(
                                activePairingCode = code,
                                statusMessage = "کد تطبیق $code را در داشبورد تأیید کنید…"
                            )
                        }
                    }
                }
            }
            val errJob = launch {
                readStream(process.errorStream, LogStream.STDERR) { line ->
                    synchronized(captured) { captured.add(line) }
                }
            }

            val exitCode = process.waitFor()
            outJob.join()
            errJob.join()

            val summary = captured.lastOrNull().orEmpty()
            val message = if (exitCode == 0) {
                summary.ifBlank { "ثبت دستگاه با کد تطبیق با موفقیت تکمیل شد." }
            } else {
                summary.ifBlank { "ثبت Headless متوقف شد یا ناموفق بود (کد خروج: $exitCode)." }
            }

            _state.update {
                it.copy(
                    operation = AgentOperation.IDLE,
                    activePairingCode = null,
                    isHeadlessWaiting = false,
                    statusMessage = message
                )
            }
            refreshStatus(preserveMessage = true)

            if (exitCode == 0) Result.success(message) else Result.failure(IllegalStateException(message))
        } catch (e: Exception) {
            val errMsg = sanitizer.sanitize("خطا در ثبت Headless: ${e.message ?: "نامشخص"}")
            appendLog(LogStream.SYSTEM, errMsg)
            _state.update {
                it.copy(
                    operation = AgentOperation.IDLE,
                    activePairingCode = null,
                    isHeadlessWaiting = false,
                    statusMessage = errMsg
                )
            }
            Result.failure(e)
        } finally {
            activeEnrollProcess = null
            operationMutex.unlock()
        }
    }

    fun cancelActiveEnrollment() {
        val process = activeEnrollProcess ?: return
        appendLog(LogStream.SYSTEM, "در حال لغو فرایند ثبت یا بازیابی…")
        runCatching { process.destroy() }
        scope.launch {
            val exited = runCatching { process.waitFor(2, TimeUnit.SECONDS) }.getOrDefault(false)
            if (!exited) {
                runCatching { process.destroyForcibly() }
            }
        }
    }

    /**
     * Wraps `recover --config-dir <DIR> --control <HTTPS_URL> [--node <NODE_ID>]`.
     * `--node` is ONLY passed when no local credential exists.
     * Recovery token is written strictly to stdin and stdin is closed immediately.
     */
    suspend fun recover(
        controlUrl: String,
        token: String,
        nodeIdForRecovery: String?
    ): Result<String> = withContext(Dispatchers.IO) {
        val cleanUrl = controlUrl.trim()
        val cleanToken = token.trim()
        val cleanNode = nodeIdForRecovery?.trim().orEmpty()

        if (!UrlValidator.isValidSecureEndpoint(cleanUrl)) {
            return@withContext Result.failure(
                IllegalArgumentException("نشانی Control Plane باید HTTPS باشد (فقط localhost/127.0.0.1 با HTTP مجاز است).")
            )
        }
        if (cleanToken.isEmpty()) {
            return@withContext Result.failure(IllegalArgumentException("توکن بازیابی الزامی است."))
        }
        if (!isBinaryAvailable()) {
            return@withContext Result.failure(IllegalStateException("فایل اجرایی بومی libmatrica_agent.so یافت نشد."))
        }
        if (!operationMutex.tryLock()) {
            return@withContext Result.failure(IllegalStateException("یک عملیات دیگر در حال اجرا است."))
        }

        sanitizer.registerSecret(cleanToken)

        try {
            if (_state.value.operation != AgentOperation.IDLE) {
                return@withContext Result.failure(IllegalStateException("ابتدا Agent را متوقف کنید، سپس بازیابی را اجرا نمایید."))
            }
            ensurePrivateDir(configDir)

            val args = mutableListOf(
                "recover",
                "--config-dir", configDir.absolutePath,
                "--control", cleanUrl
            )
            // Only pass --node when no local credential exists.
            if (!hasLocalCredential() && cleanNode.isNotEmpty()) {
                args.add("--node")
                args.add(cleanNode)
            }

            _state.update {
                it.copy(
                    operation = AgentOperation.ENROLLING,
                    activePairingCode = null,
                    isHeadlessWaiting = false,
                    statusMessage = "در حال بازیابی اعتبار دستگاه…"
                )
            }
            appendLog(LogStream.SYSTEM, "شروع recover با نشانی $cleanUrl (توکن از طریق stdin ارسال می‌شود)")

            val process = startProcess(args)
            activeEnrollProcess = process

            writeSecretToStdinAndClose(process, cleanToken)

            val captured = mutableListOf<String>()
            val outJob = launch {
                readStream(process.inputStream, LogStream.STDOUT) { line ->
                    synchronized(captured) { captured.add(line) }
                }
            }
            val errJob = launch {
                readStream(process.errorStream, LogStream.STDERR) { line ->
                    synchronized(captured) { captured.add(line) }
                }
            }

            val finished = process.waitFor(ENROLL_TIMEOUT_SECONDS, TimeUnit.SECONDS)
            if (!finished) {
                process.destroyForcibly()
            }
            outJob.join()
            errJob.join()

            val exitCode = if (finished) process.exitValue() else -1
            val summary = captured.lastOrNull().orEmpty()
            val message = when {
                !finished -> "مهلت عملیات بازیابی به پایان رسید."
                exitCode == 0 -> summary.ifBlank { "بازیابی دستگاه با موفقیت انجام شد." }
                else -> summary.ifBlank { "بازیابی ناموفق بود (کد خروج: $exitCode)." }
            }

            _state.update {
                it.copy(
                    operation = AgentOperation.IDLE,
                    statusMessage = message
                )
            }
            refreshStatus(preserveMessage = true)

            if (exitCode == 0) Result.success(message) else Result.failure(IllegalStateException(message))
        } catch (e: Exception) {
            val errMsg = sanitizer.sanitize("خطا در بازیابی دستگاه: ${e.message ?: "نامشخص"}")
            appendLog(LogStream.SYSTEM, errMsg)
            _state.update { it.copy(operation = AgentOperation.IDLE, statusMessage = errMsg) }
            Result.failure(e)
        } finally {
            activeEnrollProcess = null
            operationMutex.unlock()
        }
    }

    fun testPanelService(key: String, url: String, healthPath: String) {
        submitPanelCommand(key) { it.test(key, url, healthPath) }
    }

    fun decidePanelService(key: String, approve: Boolean) {
        submitPanelCommand(key, requireTest = approve) { it.decide(key, approve) }
    }

    private fun submitPanelCommand(
        key: String,
        requireTest: Boolean = false,
        send: (PanelChannel) -> Boolean
    ) {
        val channel = panelChannel ?: return
        // Reserve the action before enqueueing so a second tap cannot reuse this key.
        while (true) {
            val current = _state.value
            if (panelChannel !== channel || current.operation != AgentOperation.RUNNING) return
            val service = current.panelServices.firstOrNull { it.key == key } ?: return
            if (service.pending || service.active || (requireTest && !service.tested)) return
            val busy = current.copy(
                panelServices = current.panelServices.map { if (it.key == key) it.copy(pending = true, message = "") else it },
                panelError = ""
            )
            if (_state.compareAndSet(current, busy)) break
        }
        if (!send(channel)) {
            _state.update { state ->
                if (panelChannel !== channel) state
                else state.copy(
                    panelServices = state.panelServices.map { if (it.key == key) it.copy(pending = false) else it },
                    panelError = "درخواست ارسال نشد. ورودی را بررسی کنید و دوباره تلاش کنید."
                )
            }
        }
    }

    /**
     * Starts `run-app --config-dir <DIR> --gateway <HTTPS_URL> [--resources <DIR>/resources.json]`.
     * Intended to be invoked by [com.example.service.AgentForegroundService].
     */
    fun startTunnel(
        gatewayUrl: String,
        resourcesFile: File?,
        onProcessStopped: (Int) -> Unit
    ): Boolean {
        val cleanGateway = gatewayUrl.trim()
        if (!UrlValidator.isValidSecureEndpoint(cleanGateway)) {
            val msg = "نشانی Gateway معتبر نیست."
            appendLog(LogStream.SYSTEM, msg)
            _state.update { it.copy(statusMessage = msg) }
            return false
        }
        if (!isBinaryAvailable()) {
            val msg = "فایل اجرایی بومی libmatrica_agent.so برای اجرای تونل یافت نشد."
            appendLog(LogStream.SYSTEM, msg)
            _state.update { it.copy(statusMessage = msg) }
            return false
        }
        if (_state.value.operation != AgentOperation.IDLE || activeTunnelProcess != null) {
            return false
        }

        ensurePrivateDir(configDir)
        val args = mutableListOf(
            "run-app",
            "--config-dir", configDir.absolutePath,
            "--gateway", cleanGateway
        )
        if (resourcesFile != null && resourcesFile.exists() && resourcesFile.length() > 0L) {
            args.add("--resources")
            args.add(resourcesFile.absolutePath)
        }

        return try {
            val process = startProcess(args)
            val channel = PanelChannel()
            activeTunnelProcess = process
            panelChannel = channel

            _state.update {
                it.copy(
                    operation = AgentOperation.RUNNING,
                    activeGatewayUrl = cleanGateway,
                    panelServices = emptyList(),
                    panelError = "",
                    statusMessage = "تونل Agent در حال اجرا است."
                )
            }
            appendLog(LogStream.SYSTEM, "شروع تونل به Gateway: $cleanGateway")

            tunnelMonitorJob?.cancel()
            tunnelMonitorJob = scope.launch {
                val inputJob = launch {
                    try {
                        channel.writeTo(process.outputStream)
                    } catch (_: Exception) {
                        // A tunnel without a working decision channel must stop.
                        if (process.isAlive) process.destroy()
                    }
                }
                val outJob = launch {
                    try {
                        channel.readFrom(process.inputStream) { frame ->
                            _state.update { current ->
                                if (current.operation != AgentOperation.RUNNING || panelChannel !== channel) current
                                else current.copy(panelServices = frame.services, panelError = frame.error)
                            }
                        }
                    } catch (_: Exception) {
                        // Never log a malformed private frame or parser exception.
                        if (process.isAlive) process.destroy()
                    }
                }
                val errJob = launch { readStream(process.errorStream, LogStream.STDERR) {} }

                val exitCode = process.waitFor()
                panelChannel = null
                channel.close()
                inputJob.join()
                outJob.join()
                errJob.join()

                val wasStopping = _state.value.operation == AgentOperation.STOPPING
                activeTunnelProcess = null

                val stopMsg = if (wasStopping || exitCode == 0 || exitCode == 143 || exitCode == 130) {
                    "تونل Agent متوقف شد."
                } else {
                    "تونل Agent با کد خروج $exitCode متوقف شد."
                }
                appendLog(LogStream.SYSTEM, stopMsg)

                _state.update {
                    it.copy(
                        operation = AgentOperation.IDLE,
                        activeGatewayUrl = null,
                        panelServices = emptyList(),
                        panelError = "",
                        statusMessage = stopMsg
                    )
                }
                refreshStatus(preserveMessage = true)
                onProcessStopped(exitCode)
            }
            true
        } catch (e: Exception) {
            val errMsg = sanitizer.sanitize("خطا در شروع تونل: ${e.message ?: "نامشخص"}")
            appendLog(LogStream.SYSTEM, errMsg)
            activeTunnelProcess = null
            _state.update {
                it.copy(
                    operation = AgentOperation.IDLE,
                    activeGatewayUrl = null,
                    statusMessage = errMsg
                )
            }
            false
        }
    }

    /**
     * Stops the running tunnel process gracefully via SIGTERM (`process.destroy()`),
     * escalating to `destroyForcibly()` if it does not exit within 5 seconds.
     */
    fun stopTunnel() {
        val process = activeTunnelProcess ?: run {
            if (_state.value.operation == AgentOperation.RUNNING || _state.value.operation == AgentOperation.STOPPING) {
                _state.update { it.copy(operation = AgentOperation.IDLE, activeGatewayUrl = null) }
            }
            return
        }

        _state.update {
            it.copy(
                operation = AgentOperation.STOPPING,
                panelServices = emptyList(),
                panelError = "",
                statusMessage = "در حال توقف ایمن تونل Agent…"
            )
        }
        appendLog(LogStream.SYSTEM, "ارسال سیگنال توقف ایمن (SIGTERM) به Agent…")

        scope.launch {
            runCatching { process.destroy() }
            val exitedCleanly = runCatching {
                process.waitFor(STOP_GRACE_SECONDS, TimeUnit.SECONDS)
            }.getOrDefault(false)

            if (!exitedCleanly && process.isAlive) {
                appendLog(LogStream.SYSTEM, "پایان اجباری پردازه پس از اتمام مهلت توقف ایمن.")
                runCatching { process.destroyForcibly() }
            }
        }
    }

    /**
     * Safely deletes `<DIR>/credential.json` strictly when the agent is stopped.
     */
    suspend fun resetLocalCredential(): Result<String> = withContext(Dispatchers.IO) {
        if (!operationMutex.tryLock()) {
            return@withContext Result.failure(IllegalStateException("ابتدا عملیات فعال را متوقف کنید."))
        }
        try {
            if (_state.value.operation != AgentOperation.IDLE || activeTunnelProcess != null) {
                return@withContext Result.failure(
                    IllegalStateException("پاک کردن اعتبار محلی فقط هنگام توقف کامل Agent مجاز است.")
                )
            }
            val file = credentialFile
            val deleted = !file.exists() || file.delete()
            if (!deleted) {
                val msg = "حذف فایل اعتبار محلی ناموفق بود."
                _state.update { it.copy(statusMessage = msg) }
                return@withContext Result.failure(IllegalStateException(msg))
            }
            val msg = "اعتبار محلی (credential.json) با موفقیت پاک شد."
            appendLog(LogStream.SYSTEM, msg)
            _state.update { it.copy(statusMessage = msg) }
            refreshStatus(preserveMessage = true)
            Result.success(msg)
        } finally {
            operationMutex.unlock()
        }
    }

    private fun deviceHostname(): String? {
        val model = Build.MODEL?.trim().orEmpty()
        val manufacturer = Build.MANUFACTURER?.trim().orEmpty()
        val raw = when {
            model.isEmpty() -> manufacturer
            manufacturer.isEmpty() || model.startsWith(manufacturer, ignoreCase = true) -> model
            else -> "$manufacturer $model"
        }
        return raw.replace(Regex("""\s+"""), "-").takeIf { it.isNotEmpty() }
    }

    private fun startProcess(subcommandArgs: List<String>): Process {
        val command = mutableListOf(binaryFile.absolutePath)
        command.addAll(subcommandArgs)
        val pb = ProcessBuilder(command)
        pb.directory(configDir)
        val env = pb.environment()
        env["HOME"] = configDir.parentFile?.absolutePath ?: appContext.filesDir.absolutePath
        env["XDG_CONFIG_HOME"] = appContext.filesDir.absolutePath
        return pb.start()
    }

    private fun writeSecretToStdinAndClose(process: Process, secret: String) {
        process.outputStream.use { out ->
            out.write((secret + "\n").toByteArray(StandardCharsets.UTF_8))
            out.flush()
        }
    }

    private fun readStream(
        stream: java.io.InputStream,
        logStream: LogStream,
        onLine: (String) -> Unit
    ) {
        try {
            BufferedReader(InputStreamReader(stream, StandardCharsets.UTF_8)).use { reader ->
                var rawLine: String?
                while (reader.readLine().also { rawLine = it } != null) {
                    val sanitized = sanitizer.sanitize(rawLine!!)
                    if (sanitized.isNotBlank()) {
                        appendLog(logStream, sanitized)
                        onLine(sanitized)
                    }
                }
            }
        } catch (_: Exception) {
            // Stream closed during process shutdown
        }
    }

    private fun appendLog(stream: LogStream, message: String) {
        val clean = sanitizer.sanitize(message)
        if (clean.isBlank()) return
        val time = SimpleDateFormat("HH:mm:ss", Locale.US).format(Date())
        val entry = LogEntry(
            id = logIdGen.incrementAndGet(),
            timestamp = time,
            stream = stream,
            message = clean
        )
        _state.update { current ->
            val updated = (current.logs + entry).takeLast(MAX_LOG_ENTRIES)
            current.copy(logs = updated)
        }
    }

    private data class LocalCredentialMeta(
        val credentialState: CredentialState,
        val nodeId: String?,
        val expiresAt: String?
    )

    private fun inspectLocalCredentialFile(): LocalCredentialMeta {
        val file = credentialFile
        if (!file.exists() || file.length() == 0L) {
            return LocalCredentialMeta(CredentialState.MISSING, null, null)
        }
        return try {
            val json = JSONObject(file.readText(StandardCharsets.UTF_8))
            val nodeId = json.optString("node_id").ifBlank { json.optString("nodeId") }.ifBlank { null }
            val expiresAt = json.optString("expires_at").ifBlank { json.optString("expiresAt") }.ifBlank { null }
            val isExpired = expiresAt?.let { raw ->
                runCatching { Instant.parse(raw).isBefore(Instant.now()) }.getOrDefault(false)
            } ?: false

            LocalCredentialMeta(
                credentialState = if (isExpired) CredentialState.EXPIRED else CredentialState.PRESENT,
                nodeId = nodeId,
                expiresAt = expiresAt
            )
        } catch (_: Exception) {
            // File exists even if schema differs from standard JSON fields
            LocalCredentialMeta(CredentialState.PRESENT, null, null)
        }
    }

    private fun extractNodeId(output: String): String? {
        return nodeIdLineRegex.find(output)?.groupValues?.getOrNull(1)?.trim()?.takeIf { it.isNotEmpty() }
    }

    private fun extractExpiry(output: String): String? {
        return expiresLineRegex.find(output)?.groupValues?.getOrNull(1)?.trim()?.takeIf { it.isNotEmpty() }
    }

    private fun determineCredentialState(
        combinedOutput: String,
        exitCode: Int,
        localMeta: LocalCredentialMeta
    ): CredentialState {
        val lower = combinedOutput.lowercase(Locale.US)
        return when {
            !hasLocalCredential() -> CredentialState.MISSING
            lower.contains("expired") || combinedOutput.contains("منقضی") -> CredentialState.EXPIRED
            lower.contains("missing") || lower.contains("not enrolled") || combinedOutput.contains("ثبت نشده") ->
                CredentialState.MISSING
            exitCode == 0 -> localMeta.credentialState
            else -> localMeta.credentialState
        }
    }

    private fun ensurePrivateDir(dir: File) {
        if (!dir.exists()) {
            dir.mkdirs()
        }
        runCatching {
            dir.setReadable(false, false)
            dir.setWritable(false, false)
            dir.setExecutable(false, false)
            dir.setReadable(true, true)
            dir.setWritable(true, true)
            dir.setExecutable(true, true)
        }
    }

    companion object {
        const val CONFIG_DIR_NAME = "matrica-agent"
        const val BINARY_NAME = "libmatrica_agent.so"
        const val CREDENTIAL_FILE_NAME = "credential.json"
        private const val MAX_LOG_ENTRIES = 300
        private const val STATUS_TIMEOUT_SECONDS = 15L
        private const val ENROLL_TIMEOUT_SECONDS = 90L
        private const val STOP_GRACE_SECONDS = 5L

        @Volatile
        private var instance: AgentProcessManager? = null

        fun getInstance(context: Context): AgentProcessManager {
            return instance ?: synchronized(this) {
                instance ?: AgentProcessManager(context.applicationContext).also { instance = it }
            }
        }
    }
}
