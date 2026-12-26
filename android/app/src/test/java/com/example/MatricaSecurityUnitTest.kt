package com.example

import com.example.agent.LogSanitizer
import com.example.model.UrlValidator
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class MatricaSecurityUnitTest {

    @Test
    fun `url validator enforces https except loopback`() {
        assertTrue(UrlValidator.isValidSecureEndpoint("https://control.example.test"))
        assertTrue(UrlValidator.isValidSecureEndpoint("https://agent.example.test:8443"))
        assertTrue(UrlValidator.isValidSecureEndpoint("http://127.0.0.1:8080"))
        assertTrue(UrlValidator.isValidSecureEndpoint("http://localhost:8080"))

        assertFalse(UrlValidator.isValidSecureEndpoint("http://control.example.test"))
        assertFalse(UrlValidator.isValidSecureEndpoint("http://192.168.1.10:8080"))
        assertFalse(UrlValidator.isValidSecureEndpoint("ftp://control.example.test"))
        assertFalse(UrlValidator.isValidSecureEndpoint(""))
    }

    @Test
    fun `resource validator validates url and optional health path`() {
        assertTrue(UrlValidator.isValidResourceUrl("http://127.0.0.1:8080"))
        assertTrue(UrlValidator.isValidResourceUrl("https://127.0.0.1:8443"))
        assertFalse(UrlValidator.isValidResourceUrl("127.0.0.1:8080"))

        assertTrue(UrlValidator.isValidHealthPath(null))
        assertTrue(UrlValidator.isValidHealthPath(""))
        assertTrue(UrlValidator.isValidHealthPath("/ready"))
        assertFalse(UrlValidator.isValidHealthPath("ready"))
    }

    @Test
    fun `log sanitizer redacts registered secrets and bearer tokens`() {
        val sanitizer = LogSanitizer()
        val secret = "mtr_secret_token_987654321"
        sanitizer.registerSecret(secret)

        val cleanedSecret = sanitizer.sanitize("failed auth with $secret on control")
        assertFalse(cleanedSecret.contains(secret))
        assertTrue(cleanedSecret.contains("[REDACTED]"))

        val cleanedBearer = sanitizer.sanitize("Authorization: Bearer abcdef1234567890")
        assertFalse(cleanedBearer.contains("abcdef1234567890"))
        assertTrue(cleanedBearer.contains("[REDACTED]"))
    }
}
