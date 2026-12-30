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
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.CheckCircle
import androidx.compose.material.icons.filled.ContentCopy
import androidx.compose.material.icons.filled.ErrorOutline
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material.icons.filled.WarningAmber
import androidx.compose.material.icons.outlined.Devices
import androidx.compose.material.icons.outlined.Info
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDirection
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.example.R
import com.example.model.CredentialState
import com.example.ui.MatricaUiState
import com.example.ui.components.AgentOperationPill
import com.example.ui.components.LogConsoleCard
import com.example.ui.components.LtrCodeBadge
import com.example.ui.components.MatricaCard
import com.example.ui.components.MatricaSecondaryButton
import com.example.ui.components.SectionHeader
import com.example.ui.theme.MatricaBorder
import com.example.ui.theme.MatricaPrimary
import com.example.ui.theme.MatricaSurfaceTint
import com.example.ui.theme.MatricaTextPrimary
import com.example.ui.theme.MatricaTextSecondary
import com.example.ui.theme.MonoFontFamily
import com.example.ui.theme.StatusErrorBg
import com.example.ui.theme.StatusErrorBorder
import com.example.ui.theme.StatusErrorFg
import com.example.ui.theme.StatusRunningBg
import com.example.ui.theme.StatusRunningFg
import com.example.ui.theme.StatusWarningBg
import com.example.ui.theme.StatusWarningBorder
import com.example.ui.theme.StatusWarningFg

@Composable
fun DeviceStatusScreen(
    uiState: MatricaUiState,
    onRefreshStatus: () -> Unit,
    onClearLogs: () -> Unit,
    onCopiedNodeId: (String) -> Unit,
    modifier: Modifier = Modifier
) {
    val clipboard = LocalClipboardManager.current
    val copiedMsg = stringResource(R.string.action_copied_node_id)
    val status = uiState.runtime.status

    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(12.dp)
    ) {
        if (!status.binaryAvailable) {
            Surface(
                modifier = Modifier.fillMaxWidth(),
                shape = RoundedCornerShape(12.dp),
                color = StatusWarningBg,
                border = BorderStroke(1.dp, StatusWarningBorder)
            ) {
                Row(
                    modifier = Modifier.padding(14.dp),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                    verticalAlignment = Alignment.Top
                ) {
                    Icon(
                        imageVector = Icons.Filled.WarningAmber,
                        contentDescription = null,
                        tint = StatusWarningFg,
                        modifier = Modifier.size(20.dp)
                    )
                    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text(
                            text = stringResource(R.string.binary_missing),
                            style = MaterialTheme.typography.titleSmall,
                            color = StatusWarningFg
                        )
                        Text(
                            text = stringResource(R.string.binary_missing_hint),
                            style = MaterialTheme.typography.bodySmall,
                            color = StatusWarningFg
                        )
                    }
                }
            }
        }

        MatricaCard {
            SectionHeader(
                title = stringResource(R.string.section_device_status),
                icon = Icons.Outlined.Devices,
                trailing = {
                    AgentOperationPill(operation = uiState.runtime.operation)
                }
            )

            Spacer(modifier = Modifier.height(14.dp))

            // Local Credential Row
            val (credLabel, credColor, credIcon) = when (status.credentialState) {
                CredentialState.PRESENT -> Triple(
                    stringResource(R.string.credential_present),
                    StatusRunningFg,
                    Icons.Filled.CheckCircle
                )
                CredentialState.EXPIRED -> Triple(
                    stringResource(R.string.credential_expired),
                    StatusErrorFg,
                    Icons.Filled.ErrorOutline
                )
                CredentialState.UNREADABLE -> Triple(
                    stringResource(R.string.credential_unreadable),
                    StatusErrorFg,
                    Icons.Filled.ErrorOutline
                )
                CredentialState.MISSING -> Triple(
                    stringResource(R.string.credential_missing),
                    MatricaTextSecondary,
                    Icons.Outlined.Info
                )
            }

            StatusInfoRow(label = stringResource(R.string.label_local_credential)) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp)
                ) {
                    Icon(
                        imageVector = credIcon,
                        contentDescription = null,
                        tint = credColor,
                        modifier = Modifier.size(16.dp)
                    )
                    Text(
                        text = credLabel,
                        style = MaterialTheme.typography.bodyMedium,
                        color = credColor,
                        fontWeight = FontWeight.SemiBold
                    )
                }
            }

            // Node ID Row (Copyable LTR)
            if (!status.nodeId.isNullOrBlank()) {
                HorizontalDivider(
                    color = MatricaBorder.copy(alpha = 0.65f),
                    modifier = Modifier.padding(vertical = 10.dp)
                )
                StatusInfoRow(label = stringResource(R.string.label_node_id)) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(4.dp)
                    ) {
                        LtrCodeBadge(
                            text = status.nodeId,
                            modifier = Modifier.weight(1f, fill = false)
                        )
                        IconButton(
                            onClick = {
                                clipboard.setText(AnnotatedString(status.nodeId))
                                onCopiedNodeId(copiedMsg)
                            },
                            modifier = Modifier.testTag("copy_node_id_button")
                        ) {
                            Icon(
                                imageVector = Icons.Filled.ContentCopy,
                                contentDescription = stringResource(R.string.cd_copy_node_id),
                                tint = MatricaPrimary,
                                modifier = Modifier.size(18.dp)
                            )
                        }
                    }
                }
            }

            // Credential Expiration (if available)
            if (!status.expiresAt.isNullOrBlank()) {
                HorizontalDivider(
                    color = MatricaBorder.copy(alpha = 0.65f),
                    modifier = Modifier.padding(vertical = 10.dp)
                )
                StatusInfoRow(label = stringResource(R.string.label_credential_expiry)) {
                    LtrCodeBadge(text = status.expiresAt)
                }
            }

            // Agent State
            HorizontalDivider(
                color = MatricaBorder.copy(alpha = 0.65f),
                modifier = Modifier.padding(vertical = 10.dp)
            )
            StatusInfoRow(label = stringResource(R.string.label_agent_state)) {
                AgentOperationPill(operation = uiState.runtime.operation)
            }

            // Native Binary Status
            HorizontalDivider(
                color = MatricaBorder.copy(alpha = 0.65f),
                modifier = Modifier.padding(vertical = 10.dp)
            )
            StatusInfoRow(label = stringResource(R.string.label_binary_status)) {
                Text(
                    text = if (status.binaryAvailable) {
                        stringResource(R.string.binary_ready)
                    } else {
                        stringResource(R.string.binary_missing)
                    },
                    style = MaterialTheme.typography.bodyMedium,
                    color = if (status.binaryAvailable) StatusRunningFg else StatusWarningFg,
                    fontWeight = FontWeight.Medium
                )
            }

            // Private Config Dir Path
            HorizontalDivider(
                color = MatricaBorder.copy(alpha = 0.65f),
                modifier = Modifier.padding(vertical = 10.dp)
            )
            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                Text(
                    text = stringResource(R.string.label_data_dir),
                    style = MaterialTheme.typography.labelMedium,
                    color = MatricaTextSecondary
                )
                CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(8.dp))
                            .background(MatricaSurfaceTint)
                            .padding(horizontal = 10.dp, vertical = 8.dp)
                    ) {
                        Text(
                            text = status.configDirPath,
                            style = TextStyle(
                                fontFamily = MonoFontFamily,
                                fontSize = 11.5.sp,
                                color = MatricaTextPrimary,
                                textDirection = TextDirection.Ltr
                            )
                        )
                    }
                }
            }

            // Status Message Box
            if (uiState.runtime.statusMessage.isNotBlank()) {
                Spacer(modifier = Modifier.height(12.dp))
                val isErrorMsg = uiState.runtime.statusMessage.contains("خطا") ||
                    uiState.runtime.statusMessage.contains("ناموفق")
                Surface(
                    modifier = Modifier.fillMaxWidth(),
                    shape = RoundedCornerShape(8.dp),
                    color = if (isErrorMsg) StatusErrorBg else StatusRunningBg.copy(alpha = 0.55f),
                    border = BorderStroke(
                        1.dp,
                        if (isErrorMsg) StatusErrorBorder else MatricaBorder
                    )
                ) {
                    Text(
                        text = uiState.runtime.statusMessage,
                        style = MaterialTheme.typography.bodySmall,
                        color = if (isErrorMsg) StatusErrorFg else MatricaTextPrimary,
                        modifier = Modifier.padding(12.dp)
                    )
                }
            }

            Spacer(modifier = Modifier.height(16.dp))

            MatricaSecondaryButton(
                text = stringResource(R.string.action_refresh_status),
                onClick = onRefreshStatus,
                icon = Icons.Filled.Refresh,
                modifier = Modifier
                    .fillMaxWidth()
                    .testTag("refresh_status_button")
            )
        }

        LogConsoleCard(
            logs = uiState.runtime.logs,
            onClearLogs = onClearLogs,
            maxHeightDp = 200
        )
    }
}

@Composable
private fun StatusInfoRow(
    label: String,
    valueContent: @Composable () -> Unit
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.bodyMedium,
            color = MatricaTextSecondary,
            modifier = Modifier.padding(end = 12.dp)
        )
        Box(contentAlignment = Alignment.CenterEnd) {
            valueContent()
        }
    }
}
