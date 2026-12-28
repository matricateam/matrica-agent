package com.example.ui.screens

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.BatteryAlert
import androidx.compose.material.icons.filled.BatteryChargingFull
import androidx.compose.material.icons.filled.PlayArrow
import androidx.compose.material.icons.filled.Stop
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Dns
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material.icons.outlined.Router
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextDirection
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.example.R
import com.example.model.AgentOperation
import com.example.model.LocalResource
import com.example.ui.MatricaUiState
import com.example.ui.ResourceDialogState
import com.example.ui.components.LogConsoleCard
import com.example.ui.components.LtrCodeBadge
import com.example.ui.components.LtrLabeledInput
import com.example.ui.components.MatricaCard
import com.example.ui.components.MatricaPrimaryButton
import com.example.ui.components.MatricaSecondaryButton
import com.example.ui.components.SectionHeader
import com.example.ui.theme.MatricaBorder
import com.example.ui.theme.MatricaPrimary
import com.example.ui.theme.MatricaSurface
import com.example.ui.theme.MatricaSurfaceTint
import com.example.ui.theme.MatricaTextPrimary
import com.example.ui.theme.MatricaTextSecondary
import com.example.ui.theme.MonoFontFamily
import com.example.ui.theme.StatusErrorFg
import com.example.ui.theme.StatusRunningBg
import com.example.ui.theme.StatusRunningBorder
import com.example.ui.theme.StatusRunningFg
import com.example.ui.theme.StatusWarningBg
import com.example.ui.theme.StatusWarningBorder
import com.example.ui.theme.StatusWarningFg

@Composable
fun TunnelRunnerScreen(
    uiState: MatricaUiState,
    onGatewayUrlChanged: (String) -> Unit,
    onStartTunnel: () -> Unit,
    onStopTunnel: () -> Unit,
    onTestPanelService: (String, String, String) -> Unit,
    onDecidePanelService: (String, Boolean) -> Unit,
    onRequestIgnoreBatteryOptimizations: () -> Unit,
    onAddResourceClick: () -> Unit,
    onEditResourceClick: (LocalResource) -> Unit,
    onDeleteResourceClick: (String) -> Unit,
    onClearLogs: () -> Unit,
    onDismissResourceDialog: () -> Unit,
    onResourceIdChanged: (String) -> Unit,
    onResourceUrlChanged: (String) -> Unit,
    onResourceHealthPathChanged: (String) -> Unit,
    onSaveResource: () -> Unit,
    modifier: Modifier = Modifier
) {
    val isRunning = uiState.runtime.operation == AgentOperation.RUNNING
    val isBusy = uiState.isBusy

    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(12.dp)
    ) {
        // Battery Optimization Status Banner
        BatteryOptimizationBanner(
            isIgnoringOptimizations = uiState.isIgnoringBatteryOptimizations,
            onRequestIgnore = onRequestIgnoreBatteryOptimizations
        )

        // Tunnel Control Card
        MatricaCard {
            SectionHeader(
                title = stringResource(R.string.section_tunnel_runner),
                icon = Icons.Outlined.Router
            )

            Spacer(modifier = Modifier.height(14.dp))

            LtrLabeledInput(
                label = stringResource(R.string.label_gateway_url),
                value = uiState.gatewayUrlInput,
                onValueChange = onGatewayUrlChanged,
                placeholder = stringResource(R.string.placeholder_gateway_url),
                inputTestTag = "gateway_url_input",
                enabled = !isBusy,
                isError = uiState.gatewayUrlError != null,
                errorText = uiState.gatewayUrlError,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri)
            )

            Spacer(modifier = Modifier.height(14.dp))

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(10.dp)
            ) {
                MatricaPrimaryButton(
                    text = stringResource(R.string.action_start),
                    onClick = onStartTunnel,
                    enabled = !isBusy,
                    icon = Icons.Filled.PlayArrow,
                    modifier = Modifier
                        .weight(1f)
                        .testTag("start_tunnel_button")
                )
                MatricaSecondaryButton(
                    text = stringResource(R.string.action_stop),
                    onClick = onStopTunnel,
                    enabled = isRunning,
                    icon = Icons.Filled.Stop,
                    modifier = Modifier
                        .weight(1f)
                        .testTag("stop_tunnel_button")
                )
            }
        }

        PanelConfirmationsCard(
            services = uiState.runtime.panelServices,
            error = uiState.runtime.panelError,
            isRunning = isRunning,
            onTest = onTestPanelService,
            onDecision = onDecidePanelService
        )

        // Local Resources Editor Card (resources.json)
        MatricaCard {
            SectionHeader(
                title = stringResource(R.string.section_resources),
                icon = Icons.Outlined.Dns,
                trailing = {
                    MatricaSecondaryButton(
                        text = stringResource(R.string.action_add_resource),
                        onClick = onAddResourceClick,
                        enabled = !isBusy,
                        icon = Icons.Filled.Add,
                        modifier = Modifier.testTag("add_resource_button")
                    )
                }
            )

            Spacer(modifier = Modifier.height(12.dp))

            if (uiState.resources.isEmpty()) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(10.dp))
                        .background(MatricaSurfaceTint)
                        .padding(16.dp)
                ) {
                    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text(
                            text = stringResource(R.string.empty_resources_title),
                            style = MaterialTheme.typography.titleSmall,
                            color = MatricaTextPrimary
                        )
                        Text(
                            text = stringResource(R.string.empty_resources_desc),
                            style = MaterialTheme.typography.bodySmall,
                            color = MatricaTextSecondary
                        )
                    }
                }
            } else {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    uiState.resources.forEachIndexed { index, resource ->
                        ResourceItemRow(
                            resource = resource,
                            enabled = !isBusy,
                            onEdit = { onEditResourceClick(resource) },
                            onDelete = { onDeleteResourceClick(resource.id) }
                        )
                        if (index < uiState.resources.lastIndex) {
                            HorizontalDivider(color = MatricaBorder.copy(alpha = 0.65f))
                        }
                    }
                }
            }
        }

        // Sanitized Live Logs Viewer
        LogConsoleCard(
            logs = uiState.runtime.logs,
            onClearLogs = onClearLogs,
            maxHeightDp = 240
        )
    }

    if (uiState.resourceDialog.isOpen) {
        ResourceEditorDialog(
            state = uiState.resourceDialog,
            onIdChanged = onResourceIdChanged,
            onUrlChanged = onResourceUrlChanged,
            onHealthPathChanged = onResourceHealthPathChanged,
            onDismiss = onDismissResourceDialog,
            onSave = onSaveResource
        )
    }
}

@Composable
private fun BatteryOptimizationBanner(
    isIgnoringOptimizations: Boolean,
    onRequestIgnore: () -> Unit
) {
    if (isIgnoringOptimizations) {
        Surface(
            modifier = Modifier.fillMaxWidth(),
            shape = RoundedCornerShape(12.dp),
            color = StatusRunningBg,
            border = BorderStroke(1.dp, StatusRunningBorder)
        ) {
            Row(
                modifier = Modifier.padding(horizontal = 14.dp, vertical = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp)
            ) {
                Icon(
                    imageVector = Icons.Filled.BatteryChargingFull,
                    contentDescription = null,
                    tint = StatusRunningFg,
                    modifier = Modifier.size(20.dp)
                )
                Text(
                    text = stringResource(R.string.battery_opt_ok),
                    style = MaterialTheme.typography.bodySmall,
                    color = StatusRunningFg,
                    fontWeight = FontWeight.Medium
                )
            }
        }
    } else {
        Surface(
            modifier = Modifier.fillMaxWidth(),
            shape = RoundedCornerShape(12.dp),
            color = StatusWarningBg,
            border = BorderStroke(1.dp, StatusWarningBorder)
        ) {
            Column(
                modifier = Modifier.padding(14.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp)
            ) {
                Row(
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                    verticalAlignment = Alignment.Top
                ) {
                    Icon(
                        imageVector = Icons.Filled.BatteryAlert,
                        contentDescription = null,
                        tint = StatusWarningFg,
                        modifier = Modifier.size(20.dp)
                    )
                    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text(
                            text = stringResource(R.string.battery_opt_title),
                            style = MaterialTheme.typography.titleSmall,
                            color = StatusWarningFg
                        )
                        Text(
                            text = stringResource(R.string.battery_opt_desc),
                            style = MaterialTheme.typography.bodySmall,
                            color = StatusWarningFg
                        )
                    }
                }
                MatricaSecondaryButton(
                    text = stringResource(R.string.battery_opt_action),
                    onClick = onRequestIgnore,
                    modifier = Modifier
                        .fillMaxWidth()
                        .testTag("battery_opt_button")
                )
            }
        }
    }
}

@Composable
private fun ResourceItemRow(
    resource: LocalResource,
    enabled: Boolean,
    onEdit: () -> Unit,
    onDelete: () -> Unit
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(vertical = 4.dp),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically
    ) {
        Column(
            modifier = Modifier
                .weight(1f)
                .padding(end = 8.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp)
        ) {
            Row(
                horizontalArrangement = Arrangement.spacedBy(6.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                LtrCodeBadge(text = resource.id)
                if (!resource.healthPath.isNullOrBlank()) {
                    LtrCodeBadge(text = resource.healthPath)
                }
            }
            CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
                Text(
                    text = resource.url,
                    style = TextStyle(
                        fontFamily = MonoFontFamily,
                        fontSize = 12.5.sp,
                        color = MatricaTextSecondary,
                        textDirection = TextDirection.Ltr
                    ),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis
                )
            }
        }

        Row(verticalAlignment = Alignment.CenterVertically) {
            IconButton(
                onClick = onEdit,
                enabled = enabled,
                modifier = Modifier.testTag("edit_resource_${resource.id}")
            ) {
                Icon(
                    imageVector = Icons.Outlined.Edit,
                    contentDescription = stringResource(R.string.cd_edit_resource),
                    tint = MatricaPrimary,
                    modifier = Modifier.size(20.dp)
                )
            }
            IconButton(
                onClick = onDelete,
                enabled = enabled,
                modifier = Modifier.testTag("delete_resource_${resource.id}")
            ) {
                Icon(
                    imageVector = Icons.Outlined.Delete,
                    contentDescription = stringResource(R.string.cd_delete_resource),
                    tint = StatusErrorFg,
                    modifier = Modifier.size(20.dp)
                )
            }
        }
    }
}

@Composable
private fun ResourceEditorDialog(
    state: ResourceDialogState,
    onIdChanged: (String) -> Unit,
    onUrlChanged: (String) -> Unit,
    onHealthPathChanged: (String) -> Unit,
    onDismiss: () -> Unit,
    onSave: () -> Unit
) {
    val title = if (state.originalId == null) {
        stringResource(R.string.dialog_add_resource_title)
    } else {
        stringResource(R.string.dialog_edit_resource_title)
    }

    AlertDialog(
        onDismissRequest = onDismiss,
        containerColor = MatricaSurface,
        title = {
            Text(
                text = title,
                style = MaterialTheme.typography.titleMedium,
                color = MatricaTextPrimary
            )
        },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                LtrLabeledInput(
                    label = stringResource(R.string.label_resource_id),
                    value = state.idInput,
                    onValueChange = onIdChanged,
                    placeholder = stringResource(R.string.placeholder_resource_id),
                    inputTestTag = "dialog_resource_id_input"
                )
                LtrLabeledInput(
                    label = stringResource(R.string.label_resource_url),
                    value = state.urlInput,
                    onValueChange = onUrlChanged,
                    placeholder = stringResource(R.string.placeholder_resource_url),
                    inputTestTag = "dialog_resource_url_input",
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri)
                )
                LtrLabeledInput(
                    label = stringResource(R.string.label_resource_health_path),
                    value = state.healthPathInput,
                    onValueChange = onHealthPathChanged,
                    placeholder = stringResource(R.string.placeholder_resource_health_path),
                    inputTestTag = "dialog_resource_health_input"
                )
                if (!state.errorMessage.isNullOrBlank()) {
                    Text(
                        text = state.errorMessage,
                        style = MaterialTheme.typography.bodySmall,
                        color = StatusErrorFg
                    )
                }
            }
        },
        confirmButton = {
            MatricaPrimaryButton(
                text = stringResource(R.string.action_save),
                onClick = onSave,
                modifier = Modifier.testTag("dialog_resource_save_button")
            )
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(
                    text = stringResource(R.string.action_cancel),
                    color = MatricaTextSecondary
                )
            }
        }
    )
}
