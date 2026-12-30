package com.example

import android.content.Context
import android.content.Intent
import androidx.test.core.app.ApplicationProvider
import com.example.agent.AgentProcessManager
import com.example.agent.LogSanitizer
import com.example.data.ResourcesRepository
import com.example.model.AgentOperation
import com.example.model.LocalResource
import com.example.service.AgentForegroundService
import com.example.service.ownsTunnel
import java.io.File
import kotlinx.coroutines.runBlocking
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class ProfileSafetyTest {
    @Test
    fun pairingCodeOnlyReachesInteractiveState() {
        val sanitizer = LogSanitizer()
        val code = "ABCD-2345"
        val line = "کد تطبیق: $code"
        var shown: String? = null
        assertNull(sanitizer.processOutput(line) { shown = it })
        assertEquals(code, shown)
        assertNull(sanitizer.processOutput(line, null))
        assertFalse(sanitizer.sanitize("echo $code").contains(code))
        assertEquals("done", sanitizer.processOutput("done", null))
    }

    @Test
    fun repeatedStartCannotOwnAnActiveOrStoppingTunnel() {
        assertTrue(ownsTunnel(AgentOperation.RUNNING))
        assertTrue(ownsTunnel(AgentOperation.STOPPING))
        assertFalse(ownsTunnel(AgentOperation.IDLE))
    }

    @Test
    fun staleStartMeetsForegroundContractAndStops() {
        val controller = Robolectric.buildService(AgentForegroundService::class.java).create()
        try {
            val service = controller.get()
            val intent = Intent(AgentForegroundService.ACTION_START)
                .putExtra("profile_id", "stale-test-profile")
            service.onStartCommand(intent, 0, 1)
            assertTrue(shadowOf(service).lastForegroundNotificationId > 0)
            assertNull(shadowOf(service).lastForegroundNotification)
            assertTrue(shadowOf(service).isStoppedBySelf)
        } finally {
            controller.destroy()
        }
    }

    @Test
    fun deselectionCannotReadOrRecreatePreviousResources() = runBlocking {
        val context = ApplicationProvider.getApplicationContext<Context>()
        val repo = ResourcesRepository.getInstance(context)
        val root = File(context.filesDir, AgentProcessManager.CONFIG_DIR_NAME)
        val dir = File(root, "profiles/isolated")
        assertNull(repo.getResourcesFileIfNonEmpty())
        repo.select(dir)
        repo.upsertResource(null, LocalResource("alpha", "http://127.0.0.1:8000")).getOrThrow()
        val file = requireNotNull(repo.getResourcesFileIfNonEmpty())
        val original = file.readText()
        repo.select(null)
        assertNull(repo.getResourcesFileIfNonEmpty())
        assertTrue(repo.loadResources().isEmpty())
        assertTrue(repo.deleteResource("alpha").isFailure)
        assertEquals(original, file.readText())
        repo.select(File(root, "profiles/other"))
        assertTrue(repo.resources.value.isEmpty())
        assertNull(repo.getResourcesFileIfNonEmpty())
    }
}
