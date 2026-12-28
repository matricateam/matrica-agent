package com.example.agent

import com.example.model.PanelService
import kotlinx.coroutines.channels.Channel
import org.json.JSONObject
import java.io.InputStream
import java.io.OutputStream

internal data class PanelSnapshot(val services: List<PanelService>, val error: String)

/** One instance per child process. Commands can never be replayed into a new tunnel. */
internal class PanelChannel {
    private val commands = Channel<String>(capacity = 8)

    fun test(key: String, url: String, healthPath: String): Boolean {
        val command = JSONObject().put("action", "test").put("key", key)
            .put("url", url).put("healthPath", healthPath)
        return enqueue(command)
    }

    fun decide(key: String, approve: Boolean): Boolean =
        enqueue(JSONObject().put("action", if (approve) "approve" else "reject").put("key", key))

    private fun enqueue(command: JSONObject): Boolean {
        val line = command.toString()
        return line.toByteArray(Charsets.UTF_8).size <= 8192 && commands.trySend(line).isSuccess
    }

    fun close() = commands.cancel()

    suspend fun writeTo(output: OutputStream) {
        output.bufferedWriter(Charsets.UTF_8).use { writer ->
            writer.write("""{"action":"watch"}""")
            writer.newLine()
            writer.flush()
            for (line in commands) {
                writer.write(line)
                writer.newLine()
                writer.flush()
            }
        }
    }

    // Never pass these frames through the log buffer. They contain private destinations.
    fun readFrom(input: InputStream, onSnapshot: (PanelSnapshot) -> Unit) {
        input.bufferedReader(Charsets.UTF_8).useLines { lines ->
            lines.forEach { line ->
                val frame = JSONObject(line)
                val entries = frame.getJSONArray("services")
                val services = List(entries.length()) { index ->
                    val entry = entries.getJSONObject(index)
                    PanelService(
                        key = entry.getString("key"),
                        id = entry.getString("id"),
                        name = entry.getString("name"),
                        kind = entry.getString("kind"),
                        url = entry.getString("url"),
                        healthPath = entry.getString("healthPath"),
                        message = entry.getString("message"),
                        tested = entry.getBoolean("tested"),
                        pending = entry.getBoolean("pending"),
                        active = entry.getBoolean("active")
                    )
                }
                onSnapshot(PanelSnapshot(services, frame.getString("error")))
            }
        }
    }
}
