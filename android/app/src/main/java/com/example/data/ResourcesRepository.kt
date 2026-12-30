package com.example.data

import android.content.Context
import com.example.agent.AgentProcessManager
import com.example.model.LocalResource
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.nio.charset.StandardCharsets

/**
 * Manages `<appPrivateFiles>/matrica-agent/resources.json` in the exact schema expected by
 * `matrica-agent run --resources <DIR>/resources.json`:
 *
 * ```json
 * [
 *   {"id": "res_api_01", "url": "http://127.0.0.1:8080", "health_path": "/ready"}
 * ]
 * ```
 */
class ResourcesRepository private constructor(context: Context) {

    private val root = File(context.applicationContext.filesDir, AgentProcessManager.CONFIG_DIR_NAME)
    @Volatile private var configDir: File? = null

    suspend fun select(directory: File?) {
        configDir = null
        _resources.value = emptyList()
        if (directory == null) return
        require(directory == root || directory.parentFile == File(root, "profiles"))
        configDir = directory
        loadResources()
    }

    private val resourcesFile: File?
        get() = configDir?.let { File(it, RESOURCES_FILE_NAME) }

    private val _resources = MutableStateFlow<List<LocalResource>>(emptyList())
    val resources: StateFlow<List<LocalResource>> = _resources.asStateFlow()

    suspend fun loadResources(): List<LocalResource> = withContext(Dispatchers.IO) {
        val file = resourcesFile ?: return@withContext emptyList()
        if (!file.exists() || file.length() == 0L) {
            _resources.value = emptyList()
            return@withContext emptyList()
        }

        val parsed = runCatching {
            val content = file.readText(StandardCharsets.UTF_8).trim()
            if (content.isEmpty()) return@runCatching emptyList()
            val array = JSONArray(content)
            buildList {
                for (i in 0 until array.length()) {
                    val obj = array.optJSONObject(i) ?: continue
                    val id = obj.optString("id").trim()
                    val url = obj.optString("url").trim()
                    val healthPath = obj.optString("health_path").trim().ifBlank { null }
                    if (id.isNotEmpty() && url.isNotEmpty()) {
                        add(LocalResource(id = id, url = url, healthPath = healthPath))
                    }
                }
            }
        }.getOrDefault(emptyList())

        _resources.value = parsed
        parsed
    }

    suspend fun upsertResource(originalId: String?, resource: LocalResource): Result<List<LocalResource>> =
        withContext(Dispatchers.IO) {
            val normalized = LocalResource(
                id = resource.id.trim(),
                url = resource.url.trim(),
                healthPath = resource.healthPath?.trim()?.ifBlank { null }
            )
            val current = _resources.value.toMutableList()
            val duplicate = current.any { existing ->
                existing.id == normalized.id && existing.id != originalId
            }
            if (duplicate) {
                return@withContext Result.failure(
                    IllegalArgumentException("شناسهٔ Resource تکراری است.")
                )
            }

            if (originalId != null) {
                val index = current.indexOfFirst { it.id == originalId }
                if (index >= 0) {
                    current[index] = normalized
                } else {
                    current.add(normalized)
                }
            } else {
                current.add(normalized)
            }

            persistList(current)
        }

    suspend fun deleteResource(id: String): Result<List<LocalResource>> = withContext(Dispatchers.IO) {
        val updated = _resources.value.filterNot { it.id == id }
        persistList(updated)
    }

    /**
     * Returns `resources.json` only when at least one resource is configured,
     * allowing `matrica-agent run` to omit `--resources` when empty.
     */
    fun getResourcesFileIfNonEmpty(): File? {
        val file = resourcesFile ?: return null
        return if (_resources.value.isNotEmpty() && file.exists()) file else null
    }

    private fun persistList(items: List<LocalResource>): Result<List<LocalResource>> {
        return runCatching {
            val configDir = checkNotNull(this@ResourcesRepository.configDir) { "ابتدا یک پروفایل انتخاب کنید." }
            if (!configDir.exists()) {
                configDir.mkdirs()
                configDir.setReadable(false, false)
                configDir.setWritable(false, false)
                configDir.setExecutable(false, false)
                configDir.setReadable(true, true)
                configDir.setWritable(true, true)
                configDir.setExecutable(true, true)
            }

            val array = JSONArray()
            for (item in items) {
                val obj = JSONObject()
                obj.put("id", item.id)
                obj.put("url", item.url)
                if (!item.healthPath.isNullOrBlank()) {
                    obj.put("health_path", item.healthPath)
                }
                array.put(obj)
            }

            val jsonText = array.toString(2) + "\n"
            val tmpFile = File(configDir, "$RESOURCES_FILE_NAME.tmp")
            tmpFile.writeText(jsonText, StandardCharsets.UTF_8)
            tmpFile.setReadable(false, false)
            tmpFile.setWritable(false, false)
            tmpFile.setReadable(true, true)
            tmpFile.setWritable(true, true)

            val target = File(configDir, RESOURCES_FILE_NAME)
            if (!tmpFile.renameTo(target)) {
                target.writeText(jsonText, StandardCharsets.UTF_8)
                target.setReadable(false, false)
                target.setWritable(false, false)
                target.setReadable(true, true)
                target.setWritable(true, true)
                tmpFile.delete()
            }

            _resources.value = items
            items
        }
    }

    companion object {
        const val RESOURCES_FILE_NAME = "resources.json"

        @Volatile
        private var instance: ResourcesRepository? = null

        fun getInstance(context: Context): ResourcesRepository {
            return instance ?: synchronized(this) {
                instance ?: ResourcesRepository(context.applicationContext).also { instance = it }
            }
        }
    }
}
