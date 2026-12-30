package com.example.agent

import com.example.model.CredentialState
import com.example.model.DeviceStatus
import com.example.model.UrlValidator
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONObject
import java.io.File

data class ConnectionProfile(
    val id: String, val name: String, val control: String, val gateway: String,
    val auto: Boolean, val legacy: Boolean, val status: DeviceStatus
) {
    val canAutoConnect: Boolean
        get() = auto && status.credentialState == CredentialState.PRESENT &&
            gateway.startsWith("https://") && UrlValidator.isValidSecureEndpoint(gateway)
}

// Go owns migration and credential storage. Only public metadata crosses this boundary.
class ProfileCatalog(private val root: File, private val start: (List<String>) -> Process) {
    private suspend fun execute(args: List<String>): String = withContext(Dispatchers.IO) {
        val process = start(args + listOf("--config-dir", root.absolutePath))
        try {
            process.outputStream.close()
            val data = process.inputStream.bufferedReader().use { it.readText() }
            check(process.waitFor() == 0) { "عملیات پروفایل انجام نشد. نام و نشانی‌ها را بررسی کنید." }
            data.trim()
        } finally {
            process.errorStream.close()
            process.destroy()
        }
    }

    private fun decode(data: String): List<ConnectionProfile> {
        val envelope = JSONObject(data)
        require(envelope.getInt("version") == 1)
        val rows = envelope.getJSONArray("profiles")
        return List(rows.length()) { i ->
            val row = rows.getJSONObject(i)
            val id = row.getString("id")
            val dir = File(row.getString("dir"))
            require(id.isNotBlank() && (dir == root || dir == File(File(root, "profiles"), id)))
            ConnectionProfile(
                id, row.getString("name"), row.getString("control"), row.getString("gateway"),
                row.getBoolean("auto"), row.getBoolean("legacy"),
                DeviceStatus(
                    CredentialState.valueOf(row.getString("credential")),
                    row.getString("node").ifBlank { null },
                    row.getString("expiry").ifBlank { null }, dir.absolutePath, true
                )
            )
        }
    }

    suspend fun list() = decode(execute(listOf("profile", "list", "--json")))
    suspend fun status(id: String) =
        decode(execute(listOf("status", "--json", "--profile", id))).single { it.id == id }.status

    suspend fun create(name: String, control: String = "", gateway: String = "", migrateEndpoints: Boolean = false) =
        execute(buildList {
            addAll(listOf("profile", "create", "--name", name, "--control", control, "--gateway", gateway))
            if (migrateEndpoints) add("--migrate-endpoints")
        })

    suspend fun update(id: String, control: String? = null, gateway: String? = null, auto: Boolean? = null, migrateEndpoints: Boolean = false) {
        execute(buildList {
            addAll(listOf("profile", "update", "--profile", id))
            control?.let { addAll(listOf("--control", it)) }
            gateway?.let { addAll(listOf("--gateway", it)) }
            auto?.let { add("--auto-connect=" + it) }
            if (migrateEndpoints) add("--migrate-endpoints")
        })
    }

    suspend fun delete(id: String) = execute(listOf("profile", "delete", "--profile", id, "--local-only"))
    suspend fun reset(id: String) = execute(listOf("profile", "reset", "--profile", id, "--local-only"))
}
