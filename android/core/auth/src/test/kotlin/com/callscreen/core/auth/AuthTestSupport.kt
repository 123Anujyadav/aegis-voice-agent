package com.callscreen.core.auth

import com.callscreen.core.datastore.session.BlobStore
import com.callscreen.core.datastore.session.SessionKey
import com.callscreen.core.security.dpop.P256Jwk
import com.callscreen.core.security.dpop.ProofKey
import java.security.KeyPairGenerator
import java.security.Signature
import java.security.interfaces.ECPublicKey
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

/** The session store's bytes, in memory. */
internal class TestBlobs : BlobStore {
    var bytes: ByteArray? = null
    var failWrites = false
    override suspend fun read() = bytes
    override suspend fun write(bytes: ByteArray) {
        check(!failWrites) { "disk full" }
        this.bytes = bytes.copyOf()
    }
    override suspend fun clear() {
        bytes = null
    }
}

/** The session store's key, in memory. */
internal class TestSessionKey : SessionKey {
    var key: SecretKey? = null
    override fun getOrCreate(): SecretKey = key ?: KeyGenerator.getInstance("AES").apply { init(256) }.generateKey().also { key = it }
    override fun existing(): SecretKey? = key
    override fun delete() {
        key = null
    }
}

/** A software P-256 device key, standing in for Android Keystore on the JVM. */
internal class TestProofKey : ProofKey {
    private val pair = KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()
    override val publicKey: ECPublicKey = pair.public as ECPublicKey
    override fun signDer(data: ByteArray): ByteArray = Signature.getInstance("SHA256withECDSA").run {
        initSign(pair.private)
        update(data)
        sign()
    }
}

/** The RFC 7638 thumbprint of the jwk in a DPoP proof's header: the key that signed it. */
internal fun proofKeyThumbprint(proof: String): String {
    val header = Json.parseToJsonElement(String(Base64.getUrlDecoder().decode(proof.substringBefore('.')))).jsonObject
    val jwk = requireNotNull(header["jwk"]).jsonObject
    return P256Jwk(requireNotNull(jwk["x"]).jsonPrimitive.content, requireNotNull(jwk["y"]).jsonPrimitive.content).thumbprint
}
