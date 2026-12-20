package com.example.ui.components

import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.DeleteSweep
import androidx.compose.material.icons.outlined.Terminal
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.text.style.TextDirection
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.example.R
import com.example.model.AgentOperation
import com.example.model.LogEntry
import com.example.model.LogStream
import com.example.ui.theme.CodeChipBg
import com.example.ui.theme.CodeChipBorder
import com.example.ui.theme.MatricaBorder
import com.example.ui.theme.MatricaInputBorder
import com.example.ui.theme.MatricaOnPrimary
import com.example.ui.theme.MatricaPrimary
import com.example.ui.theme.MatricaSecondaryBorder
import com.example.ui.theme.MatricaSecondaryText
import com.example.ui.theme.MatricaSurface
import com.example.ui.theme.MatricaTextPrimary
import com.example.ui.theme.MatricaTextSecondary
import com.example.ui.theme.EstedadFontFamily
import com.example.ui.theme.MonoFontFamily
import com.example.ui.theme.StatusErrorBg
import com.example.ui.theme.StatusErrorBorder
import com.example.ui.theme.StatusErrorFg
import com.example.ui.theme.StatusIdleBg
import com.example.ui.theme.StatusIdleBorder
import com.example.ui.theme.StatusIdleFg
import com.example.ui.theme.StatusRunningBg
import com.example.ui.theme.StatusRunningBorder
import com.example.ui.theme.StatusRunningFg
import com.example.ui.theme.StatusWorkingBg
import com.example.ui.theme.StatusWorkingBorder
import com.example.ui.theme.StatusWorkingFg
import com.example.ui.theme.TerminalBg
import com.example.ui.theme.TerminalBorder
import com.example.ui.theme.TerminalStderr
import com.example.ui.theme.TerminalSystem
import com.example.ui.theme.TerminalText
import com.example.ui.theme.TerminalTimestamp

/**
 * Canonical Matrica white card with `#D5E0DC` border and 12.dp rounded corners.
 */
@Composable
fun MatricaCard(
    modifier: Modifier = Modifier,
    containerColor: Color = MatricaSurface,
    borderColor: Color = MatricaBorder,
    contentPadding: PaddingValues = PaddingValues(16.dp),
    content: @Composable ColumnScope.() -> Unit
) {
    Surface(
        modifier = modifier.fillMaxWidth(),
        shape = RoundedCornerShape(12.dp),
        color = containerColor,
        border = BorderStroke(1.dp, borderColor),
        shadowElevation = 0.dp
    ) {
        Column(
            modifier = Modifier.padding(contentPadding),
            content = content
        )
    }
}

@Composable
fun SectionHeader(
    title: String,
    icon: ImageVector,
    modifier: Modifier = Modifier,
    trailing: (@Composable () -> Unit)? = null
) {
    Row(
        modifier = modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            modifier = Modifier.weight(1f)
        ) {
            Box(
                modifier = Modifier
                    .size(32.dp)
                    .clip(RoundedCornerShape(8.dp))
                    .background(MaterialTheme.colorScheme.primaryContainer),
                contentAlignment = Alignment.Center
            ) {
                Icon(
                    imageVector = icon,
                    contentDescription = null,
                    tint = MatricaPrimary,
                    modifier = Modifier.size(18.dp)
                )
            }
            Text(
                text = title,
                style = MaterialTheme.typography.titleMedium,
                color = MatricaTextPrimary
            )
        }
        if (trailing != null) {
            trailing()
        }
    }
}

@Composable
fun MatricaPrimaryButton(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    icon: ImageVector? = null
) {
    Button(
        onClick = onClick,
        enabled = enabled,
        modifier = modifier.heightIn(min = 48.dp),
        shape = RoundedCornerShape(8.dp),
        colors = ButtonDefaults.buttonColors(
            containerColor = MatricaPrimary,
            contentColor = MatricaOnPrimary,
            disabledContainerColor = MatricaPrimary.copy(alpha = 0.42f),
            disabledContentColor = MatricaOnPrimary.copy(alpha = 0.85f)
        ),
        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 12.dp)
    ) {
        if (icon != null) {
            Icon(
                imageVector = icon,
                contentDescription = null,
                modifier = Modifier.size(18.dp)
            )
            Spacer(modifier = Modifier.width(8.dp))
        }
        Text(
            text = text,
            style = MaterialTheme.typography.labelLarge,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis
        )
    }
}

@Composable
fun MatricaSecondaryButton(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    icon: ImageVector? = null
) {
    OutlinedButton(
        onClick = onClick,
        enabled = enabled,
        modifier = modifier.heightIn(min = 48.dp),
        shape = RoundedCornerShape(8.dp),
        border = BorderStroke(
            width = 1.dp,
            color = if (enabled) MatricaSecondaryBorder else MatricaSecondaryBorder.copy(alpha = 0.4f)
        ),
        colors = ButtonDefaults.outlinedButtonColors(
            containerColor = MatricaSurface,
            contentColor = MatricaSecondaryText,
            disabledContentColor = MatricaSecondaryText.copy(alpha = 0.45f)
        ),
        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 12.dp)
    ) {
        if (icon != null) {
            Icon(
                imageVector = icon,
                contentDescription = null,
                modifier = Modifier.size(18.dp)
            )
            Spacer(modifier = Modifier.width(8.dp))
        }
        Text(
            text = text,
            style = MaterialTheme.typography.labelLarge,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis
        )
    }
}

@Composable
fun MatricaDestructiveButton(
    text: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    icon: ImageVector? = null
) {
    OutlinedButton(
        onClick = onClick,
        enabled = enabled,
        modifier = modifier.heightIn(min = 48.dp),
        shape = RoundedCornerShape(8.dp),
        border = BorderStroke(
            width = 1.dp,
            color = if (enabled) StatusErrorBorder else StatusErrorBorder.copy(alpha = 0.45f)
        ),
        colors = ButtonDefaults.outlinedButtonColors(
            containerColor = StatusErrorBg,
            contentColor = StatusErrorFg,
            disabledContainerColor = StatusErrorBg.copy(alpha = 0.45f),
            disabledContentColor = StatusErrorFg.copy(alpha = 0.45f)
        ),
        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 12.dp)
    ) {
        if (icon != null) {
            Icon(
                imageVector = icon,
                contentDescription = null,
                modifier = Modifier.size(18.dp)
            )
            Spacer(modifier = Modifier.width(8.dp))
        }
        Text(
            text = text,
            style = MaterialTheme.typography.labelLarge,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis
        )
    }
}

/**
 * Renders a Persian RTL field label above an LTR technical input (URL, token, node ID, resource ID)
 * styled with the exact `#80968E` Matrica input border.
 */
@Composable
fun LtrLabeledInput(
    label: String,
    value: String,
    onValueChange: (String) -> Unit,
    placeholder: String,
    modifier: Modifier = Modifier,
    inputTestTag: String? = null,
    enabled: Boolean = true,
    isError: Boolean = false,
    errorText: String? = null,
    visualTransformation: VisualTransformation = VisualTransformation.None,
    keyboardOptions: KeyboardOptions = KeyboardOptions.Default,
    trailingIcon: (@Composable () -> Unit)? = null
) {
    Column(modifier = modifier.fillMaxWidth()) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelLarge,
            color = MatricaTextPrimary,
            modifier = Modifier.padding(bottom = 6.dp)
        )
        CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
            OutlinedTextField(
                value = value,
                onValueChange = onValueChange,
                enabled = enabled,
                singleLine = true,
                isError = isError,
                visualTransformation = visualTransformation,
                keyboardOptions = keyboardOptions,
                trailingIcon = trailingIcon,
                placeholder = {
                    Text(
                        text = placeholder,
                        style = TextStyle(
                            fontFamily = MonoFontFamily,
                            fontSize = 13.sp,
                            textDirection = TextDirection.Ltr
                        ),
                        color = MatricaTextSecondary.copy(alpha = 0.6f),
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis
                    )
                },
                textStyle = TextStyle(
                    fontFamily = MonoFontFamily,
                    fontSize = 14.sp,
                    color = MatricaTextPrimary,
                    textDirection = TextDirection.Ltr
                ),
                shape = RoundedCornerShape(8.dp),
                colors = OutlinedTextFieldDefaults.colors(
                    focusedContainerColor = MatricaSurface,
                    unfocusedContainerColor = MatricaSurface,
                    disabledContainerColor = CodeChipBg,
                    focusedBorderColor = MatricaPrimary,
                    unfocusedBorderColor = MatricaInputBorder,
                    errorBorderColor = StatusErrorFg,
                    cursorColor = MatricaPrimary
                ),
                modifier = Modifier
                    .fillMaxWidth()
                    .then(if (inputTestTag != null) Modifier.testTag(inputTestTag) else Modifier)
            )
        }
        if (!errorText.isNullOrBlank()) {
            Text(
                text = errorText,
                style = MaterialTheme.typography.bodySmall,
                color = StatusErrorFg,
                modifier = Modifier.padding(top = 4.dp)
            )
        }
    }
}

@Composable
fun LtrCodeBadge(
    text: String,
    modifier: Modifier = Modifier
) {
    CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
        Box(
            modifier = modifier
                .clip(RoundedCornerShape(6.dp))
                .background(CodeChipBg)
                .border(1.dp, CodeChipBorder, RoundedCornerShape(6.dp))
                .padding(horizontal = 8.dp, vertical = 4.dp)
        ) {
            Text(
                text = text,
                style = TextStyle(
                    fontFamily = MonoFontFamily,
                    fontSize = 12.sp,
                    fontWeight = FontWeight.Medium,
                    color = MatricaTextPrimary,
                    textDirection = TextDirection.Ltr
                )
            )
        }
    }
}

@Composable
fun AgentOperationPill(
    operation: AgentOperation,
    modifier: Modifier = Modifier
) {
    val label = when (operation) {
        AgentOperation.RUNNING -> stringResource(R.string.state_running)
        AgentOperation.STOPPING -> stringResource(R.string.state_stopping)
        AgentOperation.ENROLLING -> stringResource(R.string.state_enrolling)
        AgentOperation.IDLE -> stringResource(R.string.state_stopped)
    }
    val (bg, fg, border) = when (operation) {
        AgentOperation.RUNNING -> Triple(StatusRunningBg, StatusRunningFg, StatusRunningBorder)
        AgentOperation.STOPPING, AgentOperation.ENROLLING ->
            Triple(StatusWorkingBg, StatusWorkingFg, StatusWorkingBorder)
        AgentOperation.IDLE -> Triple(StatusIdleBg, StatusIdleFg, StatusIdleBorder)
    }

    val pulseAlpha = if (operation == AgentOperation.RUNNING || operation == AgentOperation.ENROLLING) {
        val transition = rememberInfiniteTransition(label = "status_pulse")
        val animated by transition.animateFloat(
            initialValue = 0.35f,
            targetValue = 1f,
            animationSpec = infiniteRepeatable(
                animation = tween(900),
                repeatMode = RepeatMode.Reverse
            ),
            label = "dot_alpha"
        )
        animated
    } else {
        1f
    }

    Surface(
        modifier = modifier,
        shape = RoundedCornerShape(999.dp),
        color = bg,
        border = BorderStroke(1.dp, border)
    ) {
        Row(
            modifier = Modifier.padding(horizontal = 10.dp, vertical = 5.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp)
        ) {
            Box(
                modifier = Modifier
                    .size(8.dp)
                    .alpha(pulseAlpha)
                    .clip(CircleShape)
                    .background(fg)
            )
            Text(
                text = label,
                style = MaterialTheme.typography.labelMedium,
                color = fg,
                fontWeight = FontWeight.SemiBold
            )
        }
    }
}

@Composable
fun LogConsoleCard(
    logs: List<LogEntry>,
    onClearLogs: () -> Unit,
    modifier: Modifier = Modifier,
    maxHeightDp: Int = 220
) {
    val verticalScroll = rememberScrollState()

    LaunchedEffect(logs.size) {
        if (logs.isNotEmpty()) {
            verticalScroll.animateScrollTo(verticalScroll.maxValue)
        }
    }

    MatricaCard(modifier = modifier) {
        SectionHeader(
            title = stringResource(R.string.section_logs),
            icon = Icons.Outlined.Terminal,
            trailing = {
                if (logs.isNotEmpty()) {
                    IconButton(
                        onClick = onClearLogs,
                        modifier = Modifier.testTag("clear_logs_button")
                    ) {
                        Icon(
                            imageVector = Icons.Outlined.DeleteSweep,
                            contentDescription = stringResource(R.string.cd_clear_logs),
                            tint = MatricaSecondaryText,
                            modifier = Modifier.size(20.dp)
                        )
                    }
                }
            }
        )
        Spacer(modifier = Modifier.height(10.dp))

        if (logs.isEmpty()) {
            Text(
                text = stringResource(R.string.empty_logs_hint),
                style = MaterialTheme.typography.bodySmall,
                color = MatricaTextSecondary
            )
        } else {
            CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .heightIn(min = 100.dp, max = maxHeightDp.dp)
                        .clip(RoundedCornerShape(8.dp))
                        .background(TerminalBg)
                        .border(1.dp, TerminalBorder, RoundedCornerShape(8.dp))
                        .padding(10.dp)
                ) {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .verticalScroll(verticalScroll),
                        verticalArrangement = Arrangement.spacedBy(4.dp)
                    ) {
                        logs.forEach { entry ->
                            val lineColor = when (entry.stream) {
                                LogStream.STDERR -> TerminalStderr
                                LogStream.SYSTEM -> TerminalSystem
                                LogStream.STDOUT -> TerminalText
                            }
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                                verticalAlignment = Alignment.Top
                            ) {
                                Text(
                                    text = entry.timestamp,
                                    style = TextStyle(
                                        fontFamily = MonoFontFamily,
                                        fontSize = 11.sp,
                                        color = TerminalTimestamp,
                                        textDirection = TextDirection.Ltr
                                    )
                                )
                                Text(
                                    text = entry.message,
                                    modifier = Modifier.weight(1f),
                                    style = TextStyle(
                                        fontFamily = EstedadFontFamily,
                                        fontSize = 11.5.sp,
                                        lineHeight = 18.sp,
                                        color = lineColor,
                                        textDirection = TextDirection.Content
                                    )
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}
