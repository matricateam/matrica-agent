package com.example

import com.example.agent.ConnectionProfile
import com.example.model.CredentialState
import com.example.model.DeviceStatus
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ProfileTest {
    @Test
    fun automaticStartRequiresAnEnabledProfileWithValidCredentialsAndGateway() {
        val profile = ConnectionProfile(
            "id", "آزمون", "", "https://gateway.example.test", true, false,
            DeviceStatus(credentialState = CredentialState.PRESENT)
        )
        assertTrue(profile.canAutoConnect)
        assertFalse(profile.copy(auto = false).canAutoConnect)
        assertFalse(profile.copy(status = DeviceStatus(credentialState = CredentialState.UNREADABLE)).canAutoConnect)
        assertFalse(profile.copy(gateway = "http://example.test").canAutoConnect)
        assertFalse(profile.copy(gateway = "").canAutoConnect)
        assertFalse(profile.copy(status = DeviceStatus()).canAutoConnect)
        assertFalse(profile.copy(status = DeviceStatus(CredentialState.EXPIRED)).canAutoConnect)
    }
}
