package com.example.ui.screens

import androidx.compose.animation.AnimatedVisibility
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
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.ContentCopy
import androidx.compose.material.icons.filled.DeleteForever
import androidx.compose.material.icons.filled.Key
import androidx.compose.material.icons.filled.PhonelinkSetup
import androidx.compose.material.icons.filled.Restore
import androidx.compose.material.icons.filled.Visibility
import androidx.compose.material.icons.filled.VisibilityOff
import androidx.compose.material.icons.outlined.VerifiedUser
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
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
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextDirection
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.example.R
import com.example.ui.MatricaUiState
import com.example.ui.components.LogConsoleCard
import com.example.ui.components.LtrLabeledInput
import com.example.ui.components.MatricaCard
import com.example.ui.components.MatricaDestructiveButton
import com.example.ui.components.MatricaPrimaryButton
import com.example.ui.components.MatricaSecondaryButton
import com.example.ui.components.SectionHeader
import com.example.ui.theme.MatricaBorder
import com.example.ui.theme.MatricaPrimary
import com.example.ui.theme.MatricaPrimaryContainer
import com.example.ui.theme.MatricaPrimaryDeep
import com.example.ui.theme.MatricaSurface
import com.example.ui.theme.MatricaSurfaceTint
import com.example.ui.theme.MatricaTextPrimary
import com.example.ui.theme.MatricaTextSecondary
import com.example.ui.theme.MonoFontFamily
import com.example.ui.theme.StatusErrorBg
import com.example.ui.theme.StatusErrorBorder
import com.example.ui.theme.StatusErrorFg
import com.example.ui.theme.StatusRunningBg
import com.example.ui.theme.StatusRunningBorder
import com.example.ui.theme.StatusRunningFg

@Composable
fun EnrollRecoverScreen(
    uiState: MatricaUiState,
    onControlUrlChanged: (String) -> Unit,
    onTokenChanged: (String) -> Unit,
    onRecoveryNodeIdChanged: (String) -> Unit,
    onEnrollWithToken: () -> Unit,
    onEnrollHeadless: () -> Unit,
    onCancelHeadless: () -> Unit,
    onRecover: () -> Unit,
    onRequestResetCredential: () -> Unit,
    onDismissResetDialog: () -> Unit,
    onConfirmResetCredential: () -> Unit,
    onClearLogs: () -> Unit,
    onCopiedPairingCode: (String) -> Unit,
    modifier: Modifier = Modifier
) {
    val clipboard = LocalClipboardManager.current
    val copiedPairingMsg = stringResource(R.string.action_copied_pairing_code)
    var showToken by rememberSaveable { mutableStateOf(false) }

    val isBusy = uiState.isBusy
    val isEnrolled = uiState.isEnrolled
    val pairingCode = uiState.runtime.activePairingCode
    val isHeadlessWaiting = uiState.runtime.isHeadlessWaiting

    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(12.dp)
    ) {
        // Prominent Headless Pairing Code Banner
        AnimatedVisibility(visible = isHeadlessWaiting || !pairingCode.isNullOrBlank()) {
            Surface(
                modifier = Modifier.fillMaxWidth(),
                shape = RoundedCornerShape(12.dp),
                color = StatusRunningBg,
                border = BorderStroke(1.5.dp, StatusRunningBorder)
            ) {
                Column(
                    modifier = Modifier.padding(16.dp),
                    horizontalAlignment = Alignment.CenterHorizontally,
                    verticalArrangement = Arrangement.spacedBy(10.dp)
                ) {
                    Text(
                        text = stringResource(R.string.pairing_code_title),
                        style = MaterialTheme.typography.titleSmall,
                        color = StatusRunningFg
                    )

                    if (!pairingCode.isNullOrBlank()) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(6.dp)
                        ) {
                            CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
                                Box(
                                    modifier = Modifier
                                        .clip(RoundedCornerShape(10.dp))
                                        .background(MatricaSurface)
                                        .padding(horizontal = 20.dp, vertical = 12.dp)
                                ) {
                                    Text(
                                        text = pairingCode,
                                        style = TextStyle(
                                            fontFamily = MonoFontFamily,
                                            fontWeight = FontWeight.Bold,
                                            fontSize = 26.sp,
                                            letterSpacing = 3.sp,
                                            color = MatricaPrimaryDeep,
                                            textDirection = TextDirection.Ltr,
                                            textAlign = TextAlign.Center
                                        ),
                                        modifier = Modifier.testTag("headless_pairing_code_text")
                                    )
                                }
                            }
                            IconButton(
                                onClick = {
                                    clipboard.setText(AnnotatedString(pairingCode))
                                    onCopiedPairingCode(copiedPairingMsg)
                                },
                                modifier = Modifier.testTag("copy_pairing_code_button")
                            ) {
                                Icon(
                                    imageVector = Icons.Filled.ContentCopy,
                                    contentDescription = stringResource(R.string.cd_copy_pairing_code),
                                    tint = MatricaPrimary,
                                    modifier = Modifier.size(22.dp)
                                )
                            }
                        }
                    }

                    LinearProgressIndicator(
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(4.dp)
                            .clip(RoundedCornerShape(99.dp)),
                        color = MatricaPrimary,
                        trackColor = MatricaPrimaryContainer
                    )

                    Text(
                        text = stringResource(
                            if (pairingCode.isNullOrBlank()) R.string.pairing_code_fetching
                            else R.string.pairing_code_waiting
                        ),
                        style = MaterialTheme.typography.bodySmall,
                        color = StatusRunningFg,
                        textAlign = TextAlign.Center
                    )

                    MatricaSecondaryButton(
                        text = stringResource(R.string.action_cancel_headless),
                        onClick = onCancelHeadless,
                        icon = Icons.Filled.Close,
                        modifier = Modifier.testTag("cancel_headless_button")
                    )
                }
            }
        }

        // Main Enrollment / Recovery Form Card
        MatricaCard {
            SectionHeader(
                title = stringResource(R.string.section_enroll_recover),
                icon = Icons.Outlined.VerifiedUser
            )

            Spacer(modifier = Modifier.height(14.dp))

            LtrLabeledInput(
                label = stringResource(R.string.label_control_url),
                value = uiState.controlUrlInput,
                onValueChange = onControlUrlChanged,
                placeholder = stringResource(R.string.placeholder_control_url),
                inputTestTag = "control_url_input",
                enabled = !isBusy,
                isError = uiState.controlUrlError != null,
                errorText = uiState.controlUrlError,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri)
            )

            Spacer(modifier = Modifier.height(12.dp))

            LtrLabeledInput(
                label = stringResource(R.string.label_token),
                value = uiState.tokenInput,
                onValueChange = onTokenChanged,
                placeholder = stringResource(R.string.placeholder_token),
                inputTestTag = "token_input",
                enabled = !isBusy,
                isError = uiState.tokenError != null,
                errorText = uiState.tokenError,
                visualTransformation = if (showToken) {
                    VisualTransformation.None
                } else {
                    PasswordVisualTransformation()
                },
                keyboardOptions = KeyboardOptions(
                    keyboardType = KeyboardType.Password,
                    autoCorrectEnabled = false
                ),
                trailingIcon = {
                    IconButton(
                        onClick = { showToken = !showToken },
                        modifier = Modifier.testTag("toggle_token_visibility_button")
                    ) {
                        Icon(
                            imageVector = if (showToken) Icons.Filled.VisibilityOff else Icons.Filled.Visibility,
                            contentDescription = stringResource(R.string.cd_toggle_token_visibility),
                            tint = MatricaTextSecondary,
                            modifier = Modifier.size(20.dp)
                        )
                    }
                }
            )

            // Recovery Node ID field: shown ONLY when NOT enrolled
            if (!isEnrolled) {
                Spacer(modifier = Modifier.height(12.dp))
                LtrLabeledInput(
                    label = stringResource(R.string.label_recovery_node_id),
                    value = uiState.recoveryNodeIdInput,
                    onValueChange = onRecoveryNodeIdChanged,
                    placeholder = stringResource(R.string.placeholder_recovery_node_id),
                    inputTestTag = "recovery_node_id_input",
                    enabled = !isBusy
                )
            }

            Spacer(modifier = Modifier.height(16.dp))

            Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                MatricaPrimaryButton(
                    text = stringResource(R.string.action_enroll_token),
                    onClick = onEnrollWithToken,
                    enabled = !isBusy && !isEnrolled,
                    icon = Icons.Filled.Key,
                    modifier = Modifier
                        .fillMaxWidth()
                        .testTag("enroll_token_button")
                )

                MatricaSecondaryButton(
                    text = stringResource(R.string.action_enroll_headless),
                    onClick = onEnrollHeadless,
                    enabled = !isBusy && !isEnrolled,
                    icon = Icons.Filled.PhonelinkSetup,
                    modifier = Modifier
                        .fillMaxWidth()
                        .testTag("enroll_headless_button")
                )

                MatricaSecondaryButton(
                    text = stringResource(R.string.action_recover),
                    onClick = onRecover,
                    enabled = !isBusy,
                    icon = Icons.Filled.Restore,
                    modifier = Modifier
                        .fillMaxWidth()
                        .testTag("recover_button")
                )

                if (isEnrolled) {
                    MatricaDestructiveButton(
                        text = stringResource(R.string.action_reset_credential),
                        onClick = onRequestResetCredential,
                        enabled = !isBusy,
                        icon = Icons.Filled.DeleteForever,
                        modifier = Modifier
                            .fillMaxWidth()
                            .testTag("reset_credential_button")
                    )
                }
            }

            if (isEnrolled) {
                Spacer(modifier = Modifier.height(12.dp))
                Surface(
                    modifier = Modifier.fillMaxWidth(),
                    shape = RoundedCornerShape(8.dp),
                    color = MatricaSurfaceTint,
                    border = BorderStroke(1.dp, MatricaBorder)
                ) {
                    Text(
                        text = stringResource(R.string.enrolled_notice),
                        style = MaterialTheme.typography.bodySmall,
                        color = MatricaTextSecondary,
                        modifier = Modifier.padding(12.dp)
                    )
                }
            }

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
        }

        LogConsoleCard(
            logs = uiState.runtime.logs,
            onClearLogs = onClearLogs,
            maxHeightDp = 180
        )
    }

    if (uiState.showResetConfirmDialog) {
        AlertDialog(
            onDismissRequest = onDismissResetDialog,
            containerColor = MatricaSurface,
            title = {
                Text(
                    text = stringResource(R.string.dialog_reset_title),
                    style = MaterialTheme.typography.titleMedium,
                    color = MatricaTextPrimary
                )
            },
            text = {
                Text(
                    text = stringResource(R.string.dialog_reset_body),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MatricaTextSecondary
                )
            },
            confirmButton = {
                MatricaDestructiveButton(
                    text = stringResource(R.string.dialog_reset_confirm),
                    onClick = onConfirmResetCredential,
                    modifier = Modifier.testTag("confirm_reset_credential_button")
                )
            },
            dismissButton = {
                TextButton(onClick = onDismissResetDialog) {
                    Text(
                        text = stringResource(R.string.action_cancel),
                        color = MatricaTextSecondary
                    )
                }
            }
        )
    }
}
