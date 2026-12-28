package com.example.ui

import android.app.Application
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

    init {
        viewModelScope.launch {
            val savedGateway = settingsRepository.gatewayUrlFlow.first()
            val savedControl = settingsRepository.controlUrlFlow.first()
            draftState.update {
                it.copy(
                    gatewayUrlInput = savedGateway,
                    controlUrlInput = savedControl
                )
            }
        }
        viewModelScope.launch {
            resourcesRepository.loadResources()
            processManager.refreshStatus()
        }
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
        viewModelScope.launch {
            processManager.refreshStatus()
        }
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

        if (!UrlValidator.isValidSecureEndpoint(gateway)) {
            draftState.update {
                it.copy(gatewayUrlError = "نشانی Gateway باید با https:// آغاز شود (یا http:// برای localhost/127.0.0.1).")
            }
            return
        }
        if (!current.runtime.status.binaryAvailable) {
            emitMessage("فایل اجرایی بومی libmatrica_agent.so در APK یافت نشد.")
            return
        }
        if (!current.isEnrolled) {
            emitMessage("ابتدا دستگاه را در بخش «ثبت و بازیابی» ثبت کنید.")
            return
        }

        viewModelScope.launch {
            settingsRepository.saveGatewayUrl(gateway)
            AgentForegroundService.startTunnel(appContext, gateway)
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

        viewModelScope.launch {
            settingsRepository.saveControlUrl(control)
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

        viewModelScope.launch {
            settingsRepository.saveControlUrl(control)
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

        viewModelScope.launch {
            settingsRepository.saveControlUrl(control)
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
        viewModelScope.launch {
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

        viewModelScope.launch {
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
        viewModelScope.launch {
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
