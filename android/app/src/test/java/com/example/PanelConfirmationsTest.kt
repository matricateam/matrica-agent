package com.example

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performTextReplacement
import com.example.model.PanelService
import com.example.ui.screens.PanelConfirmationsCard
import com.example.ui.theme.MatricaAgentTheme
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner

@RunWith(RobolectricTestRunner::class)
class PanelConfirmationsTest {
    @get:Rule
    val compose = createComposeRule()

    private val request = PanelService(
        key = "request-1",
        id = "api",
        name = "سرویس آزمایشی",
        kind = "http",
        url = "http://127.0.0.1:8080",
        healthPath = "/ready",
        message = "",
        tested = false,
        pending = false,
        active = false
    )

    @Test
    fun `approval requires a successful test for the displayed target`() {
        val service = mutableStateOf(request)
        val tests = mutableListOf<Triple<String, String, String>>()
        val decisions = mutableListOf<Pair<String, Boolean>>()
        compose.setContent {
            MatricaAgentTheme {
                Column(Modifier.verticalScroll(rememberScrollState())) {
                    PanelConfirmationsCard(
                        services = listOf(service.value),
                        error = "",
                        isRunning = true,
                        onTest = { key, url, path -> tests.add(Triple(key, url, path)) },
                        onDecision = { key, approve -> decisions.add(key to approve) }
                    )
                }
            }
        }

        val test = compose.onNodeWithTag("panel_test_api")
        val approve = compose.onNodeWithTag("panel_approve_api")
        val reject = compose.onNodeWithTag("panel_reject_api")
        val url = compose.onNodeWithTag("panel_url_api")
        val healthPath = compose.onNodeWithTag("panel_health_path_api")
        val newUrl = "http://127.0.0.1:9090"

        approve.assertIsNotEnabled()
        reject.assertIsEnabled()
        reject.performScrollTo().performClick()
        url.performScrollTo().performTextReplacement(newUrl)
        test.performScrollTo().performClick()
        compose.runOnIdle {
            assertEquals(listOf(request.key to false), decisions)
            assertEquals(listOf(Triple(request.key, newUrl, request.healthPath)), tests)
            service.value = request.copy(pending = true)
        }

        approve.assertIsNotEnabled()
        reject.assertIsNotEnabled()
        test.assertIsNotEnabled()
        compose.runOnIdle {
            service.value = request.copy(key = "request-2", url = newUrl, message = "مقصد پاسخ نداد.")
        }

        compose.onNodeWithText("مقصد پاسخ نداد.").assertExists()
        approve.assertIsNotEnabled()
        test.performScrollTo().performClick()
        compose.runOnIdle {
            assertEquals(Triple("request-2", newUrl, request.healthPath), tests.last())
            service.value = request.copy(key = "request-3", url = newUrl, tested = true)
        }

        url.assertTextContains(newUrl)
        approve.assertIsEnabled()
        healthPath.performScrollTo().performTextReplacement("/another")
        approve.assertIsNotEnabled()

        compose.runOnIdle { service.value = request.copy(key = "request-4") }
        url.assertTextContains(request.url)
        healthPath.assertTextContains(request.healthPath)
        approve.assertIsNotEnabled()
        compose.runOnIdle {
            service.value = request.copy(key = "request-5", tested = true)
        }

        approve.performScrollTo().performClick()
        compose.runOnIdle {
            assertEquals(listOf(request.key to false, "request-5" to true), decisions)
            service.value = request.copy(key = "request-6", active = true)
        }

        compose.onNodeWithText("سرویس فعال است.").assertExists()
        url.assertIsNotEnabled()
        test.assertDoesNotExist()
        approve.assertDoesNotExist()
        reject.assertDoesNotExist()
    }
}
