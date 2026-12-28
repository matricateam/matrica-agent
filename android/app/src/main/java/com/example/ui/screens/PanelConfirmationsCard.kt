package com.example.ui.screens

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.VerifiedUser
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import com.example.R
import com.example.model.PanelService
import com.example.ui.components.LtrCodeBadge
import com.example.ui.components.LtrLabeledInput
import com.example.ui.components.MatricaCard
import com.example.ui.components.MatricaPrimaryButton
import com.example.ui.components.MatricaSecondaryButton
import com.example.ui.components.SectionHeader
import com.example.ui.theme.MatricaBorder
import com.example.ui.theme.MatricaTextSecondary
import com.example.ui.theme.StatusErrorFg
import com.example.ui.theme.StatusRunningFg

private const val PANEL_TARGET_FIELD_LIMIT = 1024

@Composable
internal fun PanelConfirmationsCard(
    services: List<PanelService>,
    error: String,
    isRunning: Boolean,
    onTest: (String, String, String) -> Unit,
    onDecision: (String, Boolean) -> Unit
) {
    MatricaCard {
        SectionHeader(title = "تأیید محلی سرویس‌های پنل", icon = Icons.Outlined.VerifiedUser)
        Spacer(modifier = Modifier.height(12.dp))

        Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (error.isNotBlank()) {
                Text(
                    text = error,
                    style = MaterialTheme.typography.bodySmall,
                    color = StatusErrorFg,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite }
                )
            } else if (services.isEmpty()) {
                Text(
                    text = if (isRunning) {
                        "هنوز درخواستی از پنل دریافت نشده است."
                    } else {
                        "برای دریافت درخواست‌های پنل، تونل را راه‌اندازی کنید."
                    },
                    style = MaterialTheme.typography.bodySmall,
                    color = MatricaTextSecondary
                )
            }

            services.forEachIndexed { index, service ->
                key(service.key) {
                    if (index > 0) {
                        HorizontalDivider(color = MatricaBorder)
                    }
                    PanelServiceForm(service, isRunning, onTest, onDecision)
                }
            }
        }
    }
}

@Composable
private fun PanelServiceForm(
    service: PanelService,
    isRunning: Boolean,
    onTest: (String, String, String) -> Unit,
    onDecision: (String, Boolean) -> Unit
) {
    var url by remember(service.url) { mutableStateOf(service.url) }
    var healthPath by remember(service.healthPath) { mutableStateOf(service.healthPath) }
    val targetChanged = url != service.url || healthPath != service.healthPath
    val canEdit = isRunning && !service.pending && !service.active
    val canApprove = canEdit && service.tested && !targetChanged

    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        if (service.name.isNotBlank()) {
            Text(text = service.name, style = MaterialTheme.typography.titleSmall)
        }
        LtrCodeBadge(text = service.id)
        if (service.kind.isNotBlank()) {
            LtrCodeBadge(text = service.kind)
        }

        LtrLabeledInput(
            label = stringResource(R.string.label_resource_url),
            value = url,
            onValueChange = { if (it.length <= PANEL_TARGET_FIELD_LIMIT) url = it },
            placeholder = stringResource(R.string.placeholder_resource_url),
            enabled = canEdit,
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
            inputTestTag = "panel_url_${service.id}"
        )
        LtrLabeledInput(
            label = stringResource(R.string.label_resource_health_path),
            value = healthPath,
            onValueChange = { if (it.length <= PANEL_TARGET_FIELD_LIMIT) healthPath = it },
            placeholder = stringResource(R.string.placeholder_resource_health_path),
            enabled = canEdit,
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
            inputTestTag = "panel_health_path_${service.id}"
        )

        val status = when {
            service.active -> service.message.ifBlank { "سرویس فعال است." }
            service.pending -> service.message.ifBlank { "عملیات در حال انجام است." }
            targetChanged -> "برای تأیید، مقصد جدید را آزمایش کنید."
            service.tested -> service.message.ifBlank { "آزمایش موفق بود. می‌توانید مقصد را تأیید کنید." }
            else -> service.message.ifBlank { "برای تأیید درخواست، ابتدا مقصد را آزمایش کنید." }
        }
        Text(
            text = status,
            style = MaterialTheme.typography.bodySmall,
            color = if (service.active || canApprove) StatusRunningFg else MatricaTextSecondary,
            modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite }
        )

        if (!service.active) {
            MatricaSecondaryButton(
                text = "آزمایش مقصد",
                onClick = { onTest(service.key, url.trim(), healthPath.trim()) },
                enabled = canEdit && url.isNotBlank(),
                modifier = Modifier.fillMaxWidth().testTag("panel_test_${service.id}")
            )
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                MatricaPrimaryButton(
                    text = "تأیید",
                    onClick = { onDecision(service.key, true) },
                    enabled = canApprove,
                    modifier = Modifier.weight(1f).testTag("panel_approve_${service.id}")
                )
                MatricaSecondaryButton(
                    text = "رد درخواست",
                    onClick = { onDecision(service.key, false) },
                    enabled = canEdit,
                    modifier = Modifier.weight(1f).testTag("panel_reject_${service.id}")
                )
            }
        }
    }
}
