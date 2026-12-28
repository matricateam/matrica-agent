package com.example

import com.example.agent.PanelChannel
import com.example.agent.PanelSnapshot
import java.io.ByteArrayOutputStream
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.yield
import org.json.JSONException
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class PanelChannelTest {
    @Test
    fun watchPrecedesOrderedCommandsAndClosedChannelsRejectOldActions() = runBlocking {
        val channel = PanelChannel()
        val out = ByteArrayOutputStream()
        val writer = launch(start = CoroutineStart.UNDISPATCHED) { channel.writeTo(out) }
        val url = "http://127.0.0.1:8080"
        assertTrue(channel.test("first", url, "/ready\nother"))
        assertTrue(channel.decide("tested", true))
        assertTrue(channel.decide("another", false))
        assertFalse(channel.test("first", url, "x".repeat(8193)))
        yield()
        channel.close()
        writer.join()
        assertFalse(channel.decide("tested", true))
        val frames = out.toString("UTF-8").trim().lines().map { JSONObject(it) }
        assertEquals(listOf("watch", "test", "approve", "reject"), frames.map { it.getString("action") })
        assertEquals(url, frames[1].getString("url"))
        assertEquals("/ready\nother", frames[1].getString("healthPath"))
        assertEquals("tested", frames[2].getString("key"))
        assertFalse(frames[2].has("url"))
    }

    @Test
    fun snapshotsReplaceEarlierServicesAndKeepTheGoRequestKey() {
        val content = """
            {"services":[{"key":"changed","id":"r1","name":"سفارش","kind":"http","url":"http://127.0.0.1:8080","healthPath":"/ready","message":"آزمون موفق بود","tested":true,"pending":false,"active":false}],"error":""}
            {"services":[],"error":"درخواست تغییر کرد"}
        """.trimIndent()
        val snapshots = mutableListOf<PanelSnapshot>()
        PanelChannel().readFrom(content.byteInputStream()) { snapshots.add(it) }
        assertEquals(2, snapshots.size)
        val tested = snapshots.first().services.single()
        assertEquals("changed", tested.key)
        assertEquals("سفارش", tested.name)
        assertTrue(tested.tested)
        assertFalse(tested.active)
        assertTrue(snapshots.last().services.isEmpty())
        assertEquals("درخواست تغییر کرد", snapshots.last().error)
    }

    @Test(expected = JSONException::class)
    fun invalidSnapshotIsNeverPresentedAsAnActionableRequest() {
        val content = """{"services":[{"key":"partial","tested":true}],"error":""}"""
        PanelChannel().readFrom(content.byteInputStream()) { error("incomplete frame delivered") }
    }
}
