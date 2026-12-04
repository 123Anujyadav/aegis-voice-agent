package com.callscreen.app.di

import com.callscreen.core.security.dpop.DeviceProofKey
import com.callscreen.core.security.dpop.GoogleNonce
import com.callscreen.core.security.dpop.P256Jwk
import com.callscreen.core.security.dpop.ProofKey
import com.callscreen.core.security.dpop.ProofKeyStore
import java.security.KeyPairGenerator
import java.security.Signature
import java.security.interfaces.ECPublicKey
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNotEquals
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test

/**
 * The app's Google nonce wiring (IdentityModule.googleSignInNonces): the nonce
 * comes from the SAME DeviceProofKey factory that signs the identity proofs,
 * so the server's recomputation from the proof's key matches it.
 */
@DisplayName("Google sign-in nonce wiring")
class GoogleSignInNoncesTest {

    /** A software key store in place of Android Keystore. */
    private class SoftwareKeys : ProofKeyStore {
        var created = 0
        private var current: ProofKey? = null
        override fun loadOrCreate(): ProofKey = current ?: SoftwareKey().also { current = it; created++ }
        override fun delete() {
            current = null
        }
    }

    private class SoftwareKey : ProofKey {
        private val pair = KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()
        override val publicKey: ECPublicKey = pair.public as ECPublicKey
        override fun signDer(data: ByteArray): ByteArray = Signature.getInstance("SHA256withECDSA").run {
            initSign(pair.private)
            update(data)
            sign()
        }
    }

    /** The thumbprint of the key that signed [proof], from its header's jwk. */
    private fun signer(proof: String): String {
        val header = String(Base64.getUrlDecoder().decode(proof.substringBefore('.')))
        fun field(name: String) = requireNotNull(Regex("\"$name\":\"([A-Za-z0-9_-]+)\"").find(header)).groupValues[1]
        return P256Jwk(field("x"), field("y")).thumbprint
    }

    @Test
    @DisplayName("the nonce is bound to the key that signs the proofs, with a fresh seed every time")
    fun sameFactoryForNonceAndProof() {
        val device = DeviceProofKey(SoftwareKeys())
        val nonces = googleSignInNonces { device.proofs() }

        val first = nonces.create()
        val proof = device.proofs().proof("POST", "https://identity.example.test/v1/auth/google")
        assertEquals(GoogleNonce.of(signer(proof), first.seed), first.nonce)

        val second = nonces.create()
        assertNotEquals(first.seed, second.seed)
        assertNotEquals(first.nonce, second.nonce)
        assertEquals(GoogleNonce.of(signer(proof), second.seed), second.nonce)
    }

    @Test
    @DisplayName("the factory is read on each call: after the key is replaced, nonces follow the new key")
    fun followsTheCurrentKey() {
        val keys = SoftwareKeys()
        val device = DeviceProofKey(keys)
        val nonces = googleSignInNonces { device.proofs() }
        nonces.create()
        device.discard() // a confirmed account deletion destroys the key
        val after = nonces.create()
        val proof = device.proofs().proof("POST", "https://identity.example.test/v1/auth/google")
        assertEquals(GoogleNonce.of(signer(proof), after.seed), after.nonce)
        assertEquals(2, keys.created)
    }
}
