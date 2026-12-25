package com.example.ui.theme

import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Shapes
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp

private val MatricaLightColorScheme = lightColorScheme(
    primary = MatricaPrimary,
    onPrimary = MatricaOnPrimary,
    primaryContainer = MatricaPrimaryContainer,
    onPrimaryContainer = MatricaOnPrimaryContainer,
    secondary = MatricaSecondaryBorder,
    onSecondary = MatricaOnPrimary,
    secondaryContainer = MatricaSurfaceTint,
    onSecondaryContainer = MatricaSecondaryText,
    tertiary = MatricaPrimaryDeep,
    onTertiary = MatricaOnPrimary,
    background = MatricaBackground,
    onBackground = MatricaTextPrimary,
    surface = MatricaSurface,
    onSurface = MatricaTextPrimary,
    surfaceVariant = MatricaSurfaceTint,
    onSurfaceVariant = MatricaTextSecondary,
    outline = MatricaInputBorder,
    outlineVariant = MatricaBorder,
    error = StatusErrorFg,
    onError = MatricaOnPrimary,
    errorContainer = StatusErrorBg,
    onErrorContainer = StatusErrorFg
)

private val MatricaShapes = Shapes(
    small = RoundedCornerShape(8.dp),
    medium = RoundedCornerShape(12.dp),
    large = RoundedCornerShape(16.dp)
)

@Composable
fun MatricaAgentTheme(
    content: @Composable () -> Unit
) {
    CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Rtl) {
        MaterialTheme(
            colorScheme = MatricaLightColorScheme,
            typography = MatricaTypography,
            shapes = MatricaShapes,
            content = content
        )
    }
}
