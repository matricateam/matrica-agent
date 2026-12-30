package com.example.ui

import android.Manifest
import android.annotation.SuppressLint
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.provider.Settings
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawing
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Devices
import androidx.compose.material.icons.filled.Router
import androidx.compose.material.icons.filled.Shield
import androidx.compose.material.icons.filled.VerifiedUser
import androidx.compose.material.icons.outlined.Devices
import androidx.compose.material.icons.outlined.Router
import androidx.compose.material.icons.outlined.VerifiedUser
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.NavigationBarItemDefaults
import androidx.compose.material3.NavigationRail
import androidx.compose.material3.NavigationRailItem
import androidx.compose.material3.NavigationRailItemDefaults
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDirection
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import com.example.R
import com.example.ui.components.AgentOperationPill
import com.example.ui.screens.DeviceStatusScreen
import com.example.ui.screens.EnrollRecoverScreen
import com.example.ui.screens.TunnelRunnerScreen
import com.example.ui.theme.MatricaBackground
import com.example.ui.theme.MatricaBorder
import com.example.ui.theme.MatricaOnPrimary
import com.example.ui.theme.MatricaPrimary
import com.example.ui.theme.MatricaPrimaryContainer
import com.example.ui.theme.MatricaPrimaryDeep
import com.example.ui.theme.MatricaSurface
import com.example.ui.theme.MatricaTextPrimary
import com.example.ui.theme.MatricaTextSecondary
import kotlinx.coroutines.flow.collectLatest

private data class NavDestination(
    val tab: AppTab,
    val labelRes: Int,
    val selectedIcon: ImageVector,
    val unselectedIcon: ImageVector,
    val testTag: String
)

private val navDestinations = listOf(
    NavDestination(
        tab = AppTab.STATUS,
        labelRes = R.string.tab_status,
        selectedIcon = Icons.Filled.Devices,
        unselectedIcon = Icons.Outlined.Devices,
        testTag = "nav_tab_status"
    ),
    NavDestination(
        tab = AppTab.RUNNER,
        labelRes = R.string.tab_runner,
        selectedIcon = Icons.Filled.Router,
        unselectedIcon = Icons.Outlined.Router,
        testTag = "nav_tab_runner"
    ),
    NavDestination(
        tab = AppTab.ENROLL,
        labelRes = R.string.tab_enroll,
        selectedIcon = Icons.Filled.VerifiedUser,
        unselectedIcon = Icons.Outlined.VerifiedUser,
        testTag = "nav_tab_enroll"
    )
)

@Composable
fun MatricaAgentApp(
    viewModel: AgentViewModel = viewModel()
) {
    val uiState by viewModel.uiState.collectAsStateWithLifecycle()
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    val snackbarHostState = remember { SnackbarHostState() }

    // Return to primary Device Status tab on system Back when on secondary tabs
    BackHandler(enabled = uiState.selectedTab != AppTab.STATUS) {
        viewModel.selectTab(AppTab.STATUS)
    }

    // Refresh battery optimization status whenever the user returns from system settings
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                viewModel.refreshBatteryOptimizationState()
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    LaunchedEffect(Unit) {
        viewModel.snackbarEvents.collectLatest { message ->
            snackbarHostState.showSnackbar(message)
        }
    }

    // Runtime POST_NOTIFICATIONS permission launcher for Android 13+ before starting ForegroundService
    val notificationPermissionLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.RequestPermission()
    ) { _ ->
        // Proceed starting the tunnel even if user declined notification banner
        viewModel.startTunnel()
    }

    val onRequestStartTunnel = {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(
                context,
                Manifest.permission.POST_NOTIFICATIONS
            ) != PackageManager.PERMISSION_GRANTED
        ) {
            notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        } else {
            viewModel.startTunnel()
        }
    }

    BoxWithConstraints(
        modifier = Modifier
            .fillMaxSize()
            .background(MatricaBackground)
    ) {
        val useNavigationRail = maxWidth >= 600.dp

        Scaffold(
            modifier = Modifier.fillMaxSize(),
            containerColor = MatricaBackground,
            contentWindowInsets = WindowInsets.safeDrawing,
            snackbarHost = { SnackbarHost(hostState = snackbarHostState) },
            topBar = {
                MatricaHeaderBar(uiState = uiState)
            },
            bottomBar = {
                if (!useNavigationRail) {
                    MatricaBottomBar(
                        selectedTab = uiState.selectedTab,
                        onSelectTab = viewModel::selectTab
                    )
                }
            }
        ) { innerPadding ->
            if (useNavigationRail) {
                Row(
                    modifier = Modifier
                        .fillMaxSize()
                        .padding(innerPadding)
                ) {
                    MatricaNavigationRail(
                        selectedTab = uiState.selectedTab,
                        onSelectTab = viewModel::selectTab
                    )
                    TabContentHost(
                        uiState = uiState,
                        viewModel = viewModel,
                        onRequestStartTunnel = onRequestStartTunnel,
                        onRequestIgnoreBatteryOptimizations = {
                            launchBatteryOptimizationIntent(context)
                        },
                        contentPadding = PaddingValues(horizontal = 24.dp, vertical = 16.dp),
                        modifier = Modifier.weight(1f)
                    )
                }
            } else {
                TabContentHost(
                    uiState = uiState,
                    viewModel = viewModel,
                    onRequestStartTunnel = onRequestStartTunnel,
                    onRequestIgnoreBatteryOptimizations = {
                        launchBatteryOptimizationIntent(context)
                    },
                    contentPadding = PaddingValues(horizontal = 16.dp, vertical = 14.dp),
                    modifier = Modifier
                        .fillMaxSize()
                        .padding(innerPadding)
                )
            }
        }
    }
}

@Composable
private fun MatricaHeaderBar(
    uiState: MatricaUiState
) {
    Surface(
        color = MatricaSurface,
        shadowElevation = 0.dp
    ) {
        Column {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .statusBarsPadding()
                    .padding(horizontal = 16.dp, vertical = 12.dp),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp)
                ) {
                    Box(
                        modifier = Modifier
                            .size(40.dp)
                            .clip(RoundedCornerShape(10.dp))
                            .background(
                                Brush.linearGradient(
                                    colors = listOf(MatricaPrimary, MatricaPrimaryDeep)
                                )
                            ),
                        contentAlignment = Alignment.Center
                    ) {
                        Icon(
                            imageVector = Icons.Filled.Shield,
                            contentDescription = null,
                            tint = MatricaOnPrimary,
                            modifier = Modifier.size(22.dp)
                        )
                    }
                    Column {
                        CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
                            Text(
                                text = stringResource(R.string.app_name),
                                style = MaterialTheme.typography.titleLarge.copy(
                                    textDirection = TextDirection.Ltr
                                ),
                                color = MatricaTextPrimary
                            )
                        }
                        Text(
                            text = stringResource(R.string.subtitle_native_agent),
                            style = MaterialTheme.typography.labelSmall,
                            color = MatricaTextSecondary
                        )
                    }
                }
                AgentOperationPill(operation = uiState.runtime.operation)
            }
            HorizontalDivider(color = MatricaBorder)
        }
    }
}

@Composable
private fun MatricaBottomBar(
    selectedTab: AppTab,
    onSelectTab: (AppTab) -> Unit
) {
    Surface(
        color = MatricaSurface,
        border = BorderStroke(1.dp, MatricaBorder)
    ) {
        NavigationBar(
            containerColor = MatricaSurface,
            tonalElevation = 0.dp
        ) {
            navDestinations.forEach { dest ->
                val selected = dest.tab == selectedTab
                NavigationBarItem(
                    selected = selected,
                    onClick = { onSelectTab(dest.tab) },
                    modifier = Modifier.testTag(dest.testTag),
                    icon = {
                        Icon(
                            imageVector = if (selected) dest.selectedIcon else dest.unselectedIcon,
                            contentDescription = stringResource(dest.labelRes)
                        )
                    },
                    label = {
                        Text(
                            text = stringResource(dest.labelRes),
                            style = MaterialTheme.typography.labelMedium,
                            fontWeight = if (selected) FontWeight.Bold else FontWeight.Medium
                        )
                    },
                    colors = NavigationBarItemDefaults.colors(
                        selectedIconColor = MatricaPrimary,
                        selectedTextColor = MatricaPrimary,
                        indicatorColor = MatricaPrimaryContainer,
                        unselectedIconColor = MatricaTextSecondary,
                        unselectedTextColor = MatricaTextSecondary
                    )
                )
            }
        }
    }
}

@Composable
private fun MatricaNavigationRail(
    selectedTab: AppTab,
    onSelectTab: (AppTab) -> Unit
) {
    Surface(
        modifier = Modifier.fillMaxHeight(),
        color = MatricaSurface,
        border = BorderStroke(1.dp, MatricaBorder)
    ) {
        NavigationRail(
            containerColor = MatricaSurface
        ) {
            Spacer(modifier = Modifier.height(12.dp))
            navDestinations.forEach { dest ->
                val selected = dest.tab == selectedTab
                NavigationRailItem(
                    selected = selected,
                    onClick = { onSelectTab(dest.tab) },
                    modifier = Modifier.testTag(dest.testTag),
                    icon = {
                        Icon(
                            imageVector = if (selected) dest.selectedIcon else dest.unselectedIcon,
                            contentDescription = stringResource(dest.labelRes)
                        )
                    },
                    label = {
                        Text(
                            text = stringResource(dest.labelRes),
                            style = MaterialTheme.typography.labelSmall,
                            fontWeight = if (selected) FontWeight.Bold else FontWeight.Medium
                        )
                    },
                    colors = NavigationRailItemDefaults.colors(
                        selectedIconColor = MatricaPrimary,
                        selectedTextColor = MatricaPrimary,
                        indicatorColor = MatricaPrimaryContainer,
                        unselectedIconColor = MatricaTextSecondary,
                        unselectedTextColor = MatricaTextSecondary
                    )
                )
            }
        }
    }
}

@Composable
private fun TabContentHost(
    uiState: MatricaUiState,
    viewModel: AgentViewModel,
    onRequestStartTunnel: () -> Unit,
    onRequestIgnoreBatteryOptimizations: () -> Unit,
    contentPadding: PaddingValues,
    modifier: Modifier = Modifier
) {
    val scrollState = rememberScrollState()

    Box(
        modifier = modifier
            .fillMaxSize()
            .verticalScroll(scrollState),
        contentAlignment = Alignment.TopCenter
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .widthIn(max = 760.dp)
                .padding(contentPadding)
        ) {
            ProfilePicker(uiState, viewModel)
            if (uiState.loadingProfiles || uiState.selectedId.isEmpty()) return@Column
            androidx.compose.runtime.key(uiState.selectedId) {
            when (uiState.selectedTab) {
                AppTab.STATUS -> DeviceStatusScreen(
                    uiState = uiState,
                    onRefreshStatus = viewModel::refreshStatus,
                    onClearLogs = viewModel::clearLogs,
                    onCopiedNodeId = viewModel::notifyCopied
                )

                AppTab.RUNNER -> TunnelRunnerScreen(
                    uiState = uiState,
                    onGatewayUrlChanged = viewModel::onGatewayUrlChanged,
                    onStartTunnel = onRequestStartTunnel,
                    onStopTunnel = viewModel::stopTunnel,
                    onTestPanelService = viewModel::testPanelService,
                    onDecidePanelService = viewModel::decidePanelService,
                    onRequestIgnoreBatteryOptimizations = onRequestIgnoreBatteryOptimizations,
                    onAddResourceClick = viewModel::openAddResourceDialog,
                    onEditResourceClick = viewModel::openEditResourceDialog,
                    onDeleteResourceClick = viewModel::deleteResource,
                    onClearLogs = viewModel::clearLogs,
                    onDismissResourceDialog = viewModel::dismissResourceDialog,
                    onResourceIdChanged = viewModel::onResourceIdChanged,
                    onResourceUrlChanged = viewModel::onResourceUrlChanged,
                    onResourceHealthPathChanged = viewModel::onResourceHealthPathChanged,
                    onSaveResource = viewModel::saveResourceFromDialog
                )

                AppTab.ENROLL -> EnrollRecoverScreen(
                    uiState = uiState,
                    onControlUrlChanged = viewModel::onControlUrlChanged,
                    onTokenChanged = viewModel::onTokenChanged,
                    onRecoveryNodeIdChanged = viewModel::onRecoveryNodeIdChanged,
                    onEnrollWithToken = viewModel::enrollWithToken,
                    onEnrollHeadless = viewModel::enrollHeadless,
                    onCancelHeadless = viewModel::cancelActiveEnrollment,
                    onRecover = viewModel::recoverDevice,
                    onRequestResetCredential = viewModel::openResetConfirmDialog,
                    onDismissResetDialog = viewModel::dismissResetConfirmDialog,
                    onConfirmResetCredential = viewModel::confirmResetLocalCredential,
                    onClearLogs = viewModel::clearLogs,
                    onCopiedPairingCode = viewModel::notifyCopied
                )
            }
            }
        }
    }
}

@SuppressLint("BatteryLife")
private fun launchBatteryOptimizationIntent(context: Context) {
    val directIntent = Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS).apply {
        data = Uri.parse("package:${context.packageName}")
        addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
    }
    val launched = runCatching {
        context.startActivity(directIntent)
        true
    }.getOrDefault(false)

    if (!launched) {
        val fallbackIntent = Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS).apply {
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        runCatching { context.startActivity(fallbackIntent) }
    }
}
