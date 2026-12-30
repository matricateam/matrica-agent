package com.example.data

import android.content.Context
import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.map

private val Context.matricaSettingsDataStore: DataStore<Preferences> by preferencesDataStore(
    name = "matrica_agent_settings"
)

/**
 * Persists non-secret endpoint settings (Gateway URL and Control Plane URL) in Jetpack DataStore.
 * Tokens and credentials are NEVER stored here.
 */
class SettingsRepository private constructor(context: Context) {

    private val dataStore = context.applicationContext.matricaSettingsDataStore

    val gatewayUrlFlow: Flow<String> = dataStore.data.map { prefs ->
        prefs[KEY_GATEWAY_URL].orEmpty()
    }

    val controlUrlFlow: Flow<String> = dataStore.data.map { prefs ->
        prefs[KEY_CONTROL_URL].orEmpty()
    }

    // null means migration has not committed. An empty ID is an explicit deselection.
    private val selection = stringPreferencesKey("selected_profile_v1")
    val selected = dataStore.data.map { it[selection] }

    suspend fun select(id: String) {
        dataStore.edit { it[selection] = id }
    }

    companion object {
        private val KEY_GATEWAY_URL = stringPreferencesKey("gateway_url")
        private val KEY_CONTROL_URL = stringPreferencesKey("control_url")

        @Volatile
        private var instance: SettingsRepository? = null

        fun getInstance(context: Context): SettingsRepository {
            return instance ?: synchronized(this) {
                instance ?: SettingsRepository(context.applicationContext).also { instance = it }
            }
        }
    }
}
