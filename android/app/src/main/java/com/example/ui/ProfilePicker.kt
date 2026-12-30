package com.example.ui

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.compose.ui.res.stringResource
import com.example.R
import com.example.model.CredentialState

@Composable
fun ProfilePicker(state: MatricaUiState, vm: AgentViewModel) {
    val profile = state.profiles.find { it.id == state.selectedId }
    var mode by remember(state.selectedId) { mutableStateOf("") }
    if (state.loadingProfiles) {
        LinearProgressIndicator(Modifier.fillMaxWidth())
        return
    }
    OutlinedButton(
        onClick = { mode = "list" }, enabled = !state.isBusy,
        modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 6.dp)
    ) {
        Text(profile?.let { it.name + " · " + it.id.takeLast(6) } ?: "انتخاب یا ساخت پروفایل")
    }
    if (profile == null) {
        Text("برای ثبت دستگاه، پروفایل بسازید یا یک پروفایل موجود را انتخاب کنید.",
            modifier = Modifier.padding(16.dp))
    }
    if (mode.isEmpty() || state.isBusy) return
    var name by remember { mutableStateOf("") }
    var control by remember { mutableStateOf(state.controlUrlInput) }
    var gateway by remember { mutableStateOf(state.gatewayUrlInput) }
    var auto by remember { mutableStateOf(profile?.auto ?: false) }
    AlertDialog(
        onDismissRequest = { mode = "" },
        title = { Text(when (mode) {
            "delete" -> "حذف محلی پروفایل"
            "create" -> "پروفایل تازه"
            "settings" -> "تنظیمات " + profile?.name.orEmpty()
            else -> "پروفایل‌های اتصال"
        }) },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                when (mode) {
                    "delete" -> Text("پروفایل «" + profile?.name + "» و اعتبار آن از این دستگاه حذف شوند؟ این کار دسترسی سرور را لغو نمی‌کند.")
                    "create" -> OutlinedTextField(name, { name = it.take(100) }, singleLine = true,
                        label = { Text("نام پروفایل") })
                    "settings" -> {
                        CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
                            OutlinedTextField(control, { control = it }, singleLine = true, label = { Text("Control (HTTPS)") })
                            OutlinedTextField(gateway, { gateway = it }, singleLine = true, label = { Text("Gateway (HTTPS)") })
                        }
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            Switch(auto, { auto = it })
                            Spacer(Modifier.width(8.dp))
                            Text("اتصال خودکار هنگام باز کردن برنامه")
                        }
                        Text("پس از توقف دستی، اتصال خودکار تا اجرای بعدی برنامه انجام نمی‌شود.")
                    }
                    else -> {
                        state.profiles.forEach { item ->
                            OutlinedButton(
                                onClick = { mode = ""; vm.selectProfile(item.id) },
                                enabled = item.id != state.selectedId, modifier = Modifier.fillMaxWidth()
                            ) {
                                Column {
                                    Text(item.name + " · " + item.id.takeLast(6))
                                    if (item.status.credentialState == CredentialState.UNREADABLE) {
                                        Text(stringResource(R.string.credential_unreadable))
                                    }
                                }
                            }
                        }
                        Button({ mode = "create" }) { Text("ساخت پروفایل") }
                        if (profile != null) {
                            TextButton({ mode = "settings" }) { Text("تنظیمات و اتصال خودکار") }
                            TextButton({ mode = "delete" }) { Text("حذف پروفایل", color = MaterialTheme.colorScheme.error) }
                        }
                    }
                }
            }
        },
        confirmButton = {
            when (mode) {
                "delete" -> Button({ mode = ""; vm.deleteProfile(state.selectedId) }) { Text("حذف محلی") }
                "create" -> Button({ mode = ""; vm.createProfile(name) }, enabled = name.isNotBlank()) { Text("ساخت") }
                "settings" -> Button({ mode = ""; vm.saveProfile(control, gateway, auto) },
                    enabled = (!auto || gateway.trim().startsWith("https://")) &&
                        (gateway.isBlank() || com.example.model.UrlValidator.isValidSecureEndpoint(gateway) &&
                            gateway.trim().startsWith("https://")) &&
                        (control.isBlank() || com.example.model.UrlValidator.isValidSecureEndpoint(control))) { Text("ذخیره") }
                else -> Unit
            }
        },
        dismissButton = { TextButton({ mode = "" }) { Text("بستن") } }
    )
}
