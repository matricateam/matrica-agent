package com.example.ui

import android.app.Application
import com.example.agent.ConnectionProfile
import java.io.File
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withTimeoutOrNull
import android.os.PowerManager
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import com.example.agent.AgentProcessManager
import com.example.data.ResourcesRepository
import com.example.data.SettingsRepository
import com.example.model.AgentOperation
import com.example.model.AgentRuntimeState
import com.example.model.CredentialState
import com.example.model.LocalResource
import com.example.model.UrlValidator
import com.example.service.AgentForegroundService
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

enum class AppTab {
    STATUS,
    RUNNER,
    ENROLL
}

data class ResourceDialogState(
    val isOpen: Boolean = false,
    val originalId: String? = null,
    val idInput: String = "",
    val urlInput: String = "",
    val healthPathInput: String = "",
    val errorMessage: String? = null
)

data class MatricaUiState(
    val profiles: List<ConnectionProfile> = emptyList(),
    val selectedId: String = "",
    val loadingProfiles: Boolean = true,
    val selectedTab: AppTab = AppTab.STATUS,
    val runtime: AgentRuntimeState = AgentRuntimeState(),
    val resources: List<LocalResource> = emptyList(),
    val gatewayUrlInput: String = "",
    val gatewayUrlError: String? = null,
    val controlUrlInput: String = "",
    val controlUrlError: String? = null,
    val tokenInput: String = "",
    val tokenError: String? = null,
    val recoveryNodeIdInput: String = "",
    val isIgnoringBatteryOptimizations: Boolean = false,
    val showResetConfirmDialog: Boolean = false,
    val resourceDialog: ResourceDialogState = ResourceDialogState()
) {
    val isEnrolled: Boolean
        get() = runtime.status.credentialState != CredentialState.MISSING ||
            !runtime.status.nodeId.isNullOrBlank()

    val isBusy: Boolean
        get() = runtime.operation != AgentOperation.IDLE
}

private data class FormDraftState(
    val profiles: List<ConnectionProfile> = emptyList(),
    val selectedId: String = "",
    val loadingProfiles: Boolean = true,
    val selectedTab: AppTab = AppTab.STATUS,
    val gatewayUrlInput: String = "",
    val gatewayUrlError: String? = null,
    val controlUrlInput: String = "",
    val controlUrlError: String? = null,
    val tokenInput: String = "",
    val tokenError: String? = null,
    val recoveryNodeIdInput: String = "",
    val isIgnoringBatteryOptimizations: Boolean = false,
    val showResetConfirmDialog: Boolean = false,
    val resourceDialog: ResourceDialogState = ResourceDialogState()
)

class AgentViewModel(application: Application) : AndroidViewModel(application) {

    private val appContext = application.applicationContext
    private val processManager = AgentProcessManager.getInstance(appContext)
    private val settingsRepository = SettingsRepository.getInstance(appContext)
    private val resourcesRepository = ResourcesRepository.getInstance(appContext)

    private val draftState = MutableStateFlow(
        FormDraftState(
            isIgnoringBatteryOptimizations = queryBatteryOptimizationIgnored()
        )
    )

    private val _snackbarEvents = MutableSharedFlow<String>(extraBufferCapacity = 4)
    val snackbarEvents: SharedFlow<String> = _snackbarEvents.asSharedFlow()

    val uiState: StateFlow<MatricaUiState> = combine(
        processManager.state,
        resourcesRepository.resources,
        draftState
    ) { runtime, resources, draft ->
        MatricaUiState(
            profiles = draft.profiles,
            selectedId = draft.selectedId,
            loadingProfiles = draft.loadingProfiles,
            selectedTab = draft.selectedTab,
            runtime = runtime,
            resources = resources,
            gatewayUrlInput = draft.gatewayUrlInput,
            gatewayUrlError = draft.gatewayUrlError,
            controlUrlInput = draft.controlUrlInput,
            controlUrlError = draft.controlUrlError,
            tokenInput = draft.tokenInput,
            tokenError = draft.tokenError,
            recoveryNodeIdInput = draft.recoveryNodeIdInput,
            isIgnoringBatteryOptimizations = draft.isIgnoringBatteryOptimizations,
            showResetConfirmDialog = draft.showResetConfirmDialog,
            resourceDialog = draft.resourceDialog
        )
    }.stateIn(
        scope = viewModelScope,
        started = SharingStarted.WhileSubscribed(5_000),
        initialValue = MatricaUiState(
            runtime = processManager.state.value,
            isIgnoringBatteryOptimizations = queryBatteryOptimizationIgnored()
        )
    )

    private val catalog = processManager.catalog

    init {
        viewModelScope.launch {
            processManager.profileLock.withLock {
                try {
                    val selected = settingsRepository.selected.first() ?: migrate()
                    val current = loadSelection(selected)
                    if (processManager.firstLaunch.getAndSet(false) && current?.canAutoConnect == true &&
                        processManager.state.value.operation == AgentOperation.IDLE) {
                        launchService(current.id, current.gateway)
                    }
                } catch (e: Exception) {
                    draftState.update { it.copy(loadingProfiles = false) }
                    emitMessage("بارگذاری پروفایل یا اتصال خودکار انجام نشد.")
                }
            }
        }
    }

    private suspend fun migrate(): String {
        val profiles = catalog.list()
        val previous = profiles.singleOrNull { it.legacy }
        val control = settingsRepository.controlUrlFlow.first()
        val gateway = settingsRepository.gatewayUrlFlow.first()
        // Only fill missing values. If interrupted before DataStore commit, retry safely.
        val id = when {
            previous != null -> {
                if (previous.control.isEmpty() || previous.gateway.isEmpty()) {
                    catalog.update(previous.id, control.takeIf { previous.control.isEmpty() },
                        gateway.takeIf { previous.gateway.isEmpty() }, migrateEndpoints = true)
                }
                previous.id
            }
            profiles.isEmpty() && (control.isNotBlank() || gateway.isNotBlank()) ->
                catalog.create("پیش‌فرض", control, gateway, migrateEndpoints = true)
            profiles.size == 1 && profiles.single().name == "پیش‌فرض" -> profiles.single().id
            else -> ""
        }
        val migrated = if (id.isEmpty()) null else catalog.list().single { it.id == id }
        settingsRepository.select(id)
        if (migrated != null && gateway.isNotBlank() && migrated.gateway.isEmpty()) {
            emitMessage("نشانی درگاه قبلی پذیرفته نشد. نشانی HTTPS را در تنظیمات پروفایل وارد کنید.")
        }
        return id
    }

    private suspend fun loadSelection(id: String): ConnectionProfile? {
        val profiles = catalog.list()
        val profile = profiles.singleOrNull { it.id == id }
        if (processManager.state.value.operation == AgentOperation.IDLE) {
            processManager.select(profile)
        } else {
            check(processManager.selectedId == id)
        }
        resourcesRepository.select(profile?.let { File(it.status.configDirPath) })
        draftState.value = FormDraftState(
            profiles = profiles, selectedId = profile?.id.orEmpty(), loadingProfiles = false,
            controlUrlInput = profile?.control.orEmpty(), gatewayUrlInput = profile?.gateway.orEmpty(),
            isIgnoringBatteryOptimizations = queryBatteryOptimizationIgnored()
        )
        return profile
    }

    // Reject overlapping actions instead of executing a stale form after a switch.
    private fun exclusive(block: suspend (String) -> Unit) {
        val expected = draftState.value.selectedId
        if (expected != uiState.value.selectedId) return
        if (!processManager.profileLock.tryLock()) return
        viewModelScope.launch(start = kotlinx.coroutines.CoroutineStart.UNDISPATCHED) {
            try {
                check(expected == processManager.selectedId && !draftState.value.loadingProfiles)
                check(processManager.state.value.operation == AgentOperation.IDLE)
                block(expected)
            } catch (e: Exception) {
                emitMessage("عملیات انجام نشد. وضعیت اتصال و نشانی‌های پروفایل را بررسی کنید.")
            } finally {
                processManager.profileLock.unlock()
            }
        }
    }

    private fun changeProfile(action: suspend (String) -> String) = exclusive { old ->
        draftState.update { it.copy(loadingProfiles = true) }
        try {
            val next = action(old)
            settingsRepository.select(next)
            loadSelection(next)
        } catch (e: Exception) {
            loadSelection(settingsRepository.selected.first().orEmpty())
            throw e
        } finally {
            draftState.update { it.copy(loadingProfiles = false) }
        }
    }

    fun createProfile(name: String) = changeProfile { catalog.create(name.trim()) }
    fun selectProfile(id: String) = changeProfile {
        check(catalog.list().any { p -> p.id == id })
        id
    }

    fun deleteProfile(id: String) = changeProfile { current ->
        check(current == id && id.isNotEmpty())
        catalog.delete(id)
        ""
    }

    fun saveProfile(control: String, gateway: String, auto: Boolean) = changeProfile { id ->
        require(id.isNotEmpty() && (!auto || gateway.trim().startsWith("https://")))
        catalog.update(id, control.trim(), gateway.trim(), auto)
        id
    }

    private suspend fun launchService(id: String, gateway: String) {
        AgentForegroundService.startTunnel(appContext, gateway, id)
        withTimeoutOrNull(5000) {
            processManager.state.first { it.operation != AgentOperation.IDLE }
        } ?: emitMessage("شروع اتصال تأیید نشد. وضعیت دستگاه را بررسی کنید.")
    }

    fun selectTab(tab: AppTab) {
        draftState.update { it.copy(selectedTab = tab) }
    }

    fun refreshBatteryOptimizationState() {
        draftState.update {
            it.copy(isIgnoringBatteryOptimizations = queryBatteryOptimizationIgnored())
        }
    }

    fun refreshStatus() {
        viewModelScope.launch { processManager.refreshStatus() }
    }

    fun clearLogs() {
        processManager.clearLogs()
    }

    fun onGatewayUrlChanged(value: String) {
        draftState.update { it.copy(gatewayUrlInput = value, gatewayUrlError = null) }
    }

    fun onControlUrlChanged(value: String) {
        draftState.update { it.copy(controlUrlInput = value, controlUrlError = null) }
    }

    fun onTokenChanged(value: String) {
        draftState.update { it.copy(tokenInput = value, tokenError = null) }
    }

    fun onRecoveryNodeIdChanged(value: String) {
        draftState.update { it.copy(recoveryNodeIdInput = value) }
    }

    fun startTunnel() {
        val current = uiState.value
        val gateway = current.gatewayUrlInput.trim()

        if (!gateway.startsWith("https://") || !UrlValidator.isValidSecureEndpoint(gateway)) {
            draftState.update {
                it.copy(gatewayUrlError = "نشانی Gateway باید با https:// آغاز شود.")
            }
            return
        }
        if (!current.runtime.status.binaryAvailable) {
            emitMessage("فایل اجرایی بومی libmatrica_agent.so در APK یافت نشد.")
            return
        }
        if (current.runtime.status.credentialState == CredentialState.UNREADABLE) {
            emitMessage("اعتبار این پروفایل قابل خواندن نیست. آن را در بخش ثبت و بازیابی بازنشانی کنید.")
            return
        }
        if (!current.isEnrolled) {
            emitMessage("ابتدا دستگاه را در بخش «ثبت و بازیابی» ثبت کنید.")
            return
        }

        exclusive { id ->
            catalog.update(id, gateway = gateway)
            launchService(id, gateway)
        }
    }

    fun stopTunnel() {
        AgentForegroundService.stopTunnel(appContext)
    }

    fun testPanelService(key: String, url: String, healthPath: String) {
        processManager.testPanelService(key, url, healthPath)
    }

    fun decidePanelService(key: String, approve: Boolean) {
        processManager.decidePanelService(key, approve)
    }

    fun enrollWithToken() {
        val current = uiState.value
        val control = current.controlUrlInput.trim()
        val token = current.tokenInput.trim()

        var hasError = false
        if (!UrlValidator.isValidSecureEndpoint(control)) {
            draftState.update {
                it.copy(controlUrlError = "نشانی Control Plane باید HTTPS باشد (فقط localhost/127.0.0.1 با HTTP مجاز است).")
            }
            hasError = true
        }
        if (token.isEmpty()) {
            draftState.update {
                it.copy(tokenError = "لطفاً توکن ثبت یا بازیابی را وارد کنید.")
            }
            hasError = true
        }
        if (hasError) return

        // Clear token input from UI state immediately before running process.
        draftState.update { it.copy(tokenInput = "", tokenError = null) }

        exclusive { id ->
            catalog.update(id, control = control)
            val result = processManager.enrollWithToken(control, token)
            result.onSuccess { emitMessage(it) }
                .onFailure { emitMessage(it.message ?: "ثبت دستگاه ناموفق بود.") }
        }
    }

    fun enrollHeadless() {
        val current = uiState.value
        val control = current.controlUrlInput.trim()

        if (!UrlValidator.isValidSecureEndpoint(control)) {
            draftState.update {
                it.copy(controlUrlError = "نشانی Control Plane باید HTTPS باشد (فقط localhost/127.0.0.1 با HTTP مجاز است).")
            }
            return
        }

        exclusive { id ->
            catalog.update(id, control = control)
            val result = processManager.enrollHeadless(control)
            result.onSuccess { emitMessage(it) }
                .onFailure { emitMessage(it.message ?: "ثبت با کد تطبیق تکمیل نشد.") }
        }
    }

    fun cancelActiveEnrollment() {
        processManager.cancelActiveEnrollment()
    }

    fun recoverDevice() {
        val current = uiState.value
        val control = current.controlUrlInput.trim()
        val token = current.tokenInput.trim()
        val nodeId = current.recoveryNodeIdInput.trim().ifBlank { null }

        var hasError = false
        if (!UrlValidator.isValidSecureEndpoint(control)) {
            draftState.update {
                it.copy(controlUrlError = "نشانی Control Plane باید HTTPS باشد (فقط localhost/127.0.0.1 با HTTP مجاز است).")
            }
            hasError = true
        }
        if (token.isEmpty()) {
            draftState.update {
                it.copy(tokenError = "لطفاً توکن بازیابی را وارد کنید.")
            }
            hasError = true
        }
        if (hasError) return

        // Clear token input immediately so it never lingers in state.
        draftState.update { it.copy(tokenInput = "", tokenError = null) }

        exclusive { id ->
            catalog.update(id, control = control)
            val result = processManager.recover(control, token, nodeId)
            result.onSuccess {
                draftState.update { state -> state.copy(recoveryNodeIdInput = "") }
                emitMessage(it)
            }.onFailure {
                emitMessage(it.message ?: "بازیابی ناموفق بود.")
            }
        }
    }

    fun openResetConfirmDialog() {
        draftState.update { it.copy(showResetConfirmDialog = true) }
    }

    fun dismissResetConfirmDialog() {
        draftState.update { it.copy(showResetConfirmDialog = false) }
    }

    fun confirmResetLocalCredential() {
        draftState.update { it.copy(showResetConfirmDialog = false) }
        exclusive { selected ->
            check(selected.isNotEmpty())
            val result = processManager.resetLocalCredential()
            result.onSuccess { emitMessage(it) }
                .onFailure { emitMessage(it.message ?: "حذف اعتبار محلی ناموفق بود.") }
        }
    }

    // Resource Editor Dialog Actions
    fun openAddResourceDialog() {
        draftState.update {
            it.copy(resourceDialog = ResourceDialogState(isOpen = true))
        }
    }

    fun openEditResourceDialog(resource: LocalResource) {
        draftState.update {
            it.copy(
                resourceDialog = ResourceDialogState(
                    isOpen = true,
                    originalId = resource.id,
                    idInput = resource.id,
                    urlInput = resource.url,
                    healthPathInput = resource.healthPath.orEmpty(),
                    errorMessage = null
                )
            )
        }
    }

    fun dismissResourceDialog() {
        draftState.update { it.copy(resourceDialog = ResourceDialogState()) }
    }

    fun onResourceIdChanged(value: String) {
        draftState.update {
            it.copy(resourceDialog = it.resourceDialog.copy(idInput = value, errorMessage = null))
        }
    }

    fun onResourceUrlChanged(value: String) {
        draftState.update {
            it.copy(resourceDialog = it.resourceDialog.copy(urlInput = value, errorMessage = null))
        }
    }

    fun onResourceHealthPathChanged(value: String) {
        draftState.update {
            it.copy(resourceDialog = it.resourceDialog.copy(healthPathInput = value, errorMessage = null))
        }
    }

    fun saveResourceFromDialog() {
        val dialog = draftState.value.resourceDialog
        val id = dialog.idInput.trim()
        val url = dialog.urlInput.trim()
        val healthPath = dialog.healthPathInput.trim().ifBlank { null }

        val error = when {
            id.isEmpty() -> "شناسهٔ Resource الزامی است."
            !UrlValidator.isValidResourceUrl(url) -> "نشانی محلی باید با http:// یا https:// شروع شود."
            !UrlValidator.isValidHealthPath(healthPath) -> "مسیر سلامت باید با / شروع شود یا خالی باشد."
            else -> null
        }

        if (error != null) {
            draftState.update {
                it.copy(resourceDialog = it.resourceDialog.copy(errorMessage = error))
            }
            return
        }

        exclusive { selected ->
            check(selected.isNotEmpty())
            val result = resourcesRepository.upsertResource(
                originalId = dialog.originalId,
                resource = LocalResource(id = id, url = url, healthPath = healthPath)
            )
            result.onSuccess {
                draftState.update { it.copy(resourceDialog = ResourceDialogState()) }
                emitMessage("فایل resources.json ذخیره شد.")
            }.onFailure { err ->
                draftState.update {
                    it.copy(
                        resourceDialog = it.resourceDialog.copy(
                            errorMessage = err.message ?: "ذخیرهٔ Resource ناموفق بود."
                        )
                    )
                }
            }
        }
    }

    fun deleteResource(id: String) {
        exclusive { selected ->
            check(selected.isNotEmpty())
            val result = resourcesRepository.deleteResource(id)
            result.onSuccess { emitMessage("Resource حذف شد.") }
                .onFailure { emitMessage(it.message ?: "حذف Resource ناموفق بود.") }
        }
    }

    fun notifyCopied(message: String) {
        emitMessage(message)
    }

    private fun emitMessage(message: String) {
        _snackbarEvents.tryEmit(message)
    }

    private fun queryBatteryOptimizationIgnored(): Boolean {
        val pm = appContext.getSystemService(PowerManager::class.java) ?: return false
        return pm.isIgnoringBatteryOptimizations(appContext.packageName)
    }
}
