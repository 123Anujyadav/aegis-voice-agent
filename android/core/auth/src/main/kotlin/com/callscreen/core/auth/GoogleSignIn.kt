package com.callscreen.core.auth

import com.callscreen.core.network.identity.IdentityError

/*
 * Google sign-in (ADR-0035 D35.4) as the authenticator sees it: two small
 * interfaces, so it holds no Android or Google library type.
 *
 * - GoogleSignInNonces gives the nonce to ask Google for, bound to THIS
 *   device's proof key, and the seed it was made from. The app builds it from
 *   the same DeviceProofKey factory that signs every DPoP proof
 *   (app/di/IdentityModule.kt), so the server, which recomputes the nonce from
 *   the proof's key and the seed, finds the same value.
 * - GoogleCredentialSource asks Google for an ID token for that nonce. It is
 *   given per call: Credential Manager needs the current Activity. A3
 *   implements it; tests use fakes.
 */

/** A nonce to ask Google for, and the seed the server recomputes it from. toString shows neither. */
public class GoogleNonceRequest(public val nonce: String, public val seed: String) {
    override fun toString(): String = "GoogleNonceRequest(nonce=<redacted>, seed=<redacted>)"
}

/** Makes a fresh [GoogleNonceRequest] for this device's proof key, every call a new seed. */
public fun interface GoogleSignInNonces {
    public fun create(): GoogleNonceRequest
}

/** What asking Google for an ID token gave. */
public sealed interface GoogleCredentialResult {
    /** An ID token for the nonce asked for. toString never shows it. */
    public class Token(public val idToken: String) : GoogleCredentialResult {
        override fun toString(): String = "Token(idToken=<redacted>)"
    }

    /** The person closed the Google sheet. */
    public data object Cancelled : GoogleCredentialResult

    /** No Google account on this phone that can sign in. */
    public data object NoCredential : GoogleCredentialResult

    /** Google sign-in could not run on this phone now (for example Google Play services unavailable). */
    public data object Unavailable : GoogleCredentialResult
}

/** Asks Google for an ID token whose nonce claim is [nonce]. */
public fun interface GoogleCredentialSource {
    public suspend fun idToken(nonce: String): GoogleCredentialResult
}

/** The outcome of a Google sign-in. */
public sealed interface GoogleSignInOutcome {
    /** The session is stored on this phone. */
    public data object SignedIn : GoogleSignInOutcome

    /** A session is already stored: nothing was sent, and it is kept. Sign out first. */
    public data object AlreadySignedIn : GoogleSignInOutcome

    /** This build has no Google sign-in (no nonce source configured). Nothing was asked or sent. */
    public data object NotConfigured : GoogleSignInOutcome

    /** The person closed the Google sheet. Nothing was sent. */
    public data object Cancelled : GoogleSignInOutcome

    /** No Google account on this phone. Nothing was sent. */
    public data object NoGoogleAccount : GoogleSignInOutcome

    /** Google sign-in could not run on this phone now. Nothing was sent. */
    public data object CredentialUnavailable : GoogleSignInOutcome

    /** The server refused the sign-in (one answer for every reason; ERR_SIGN_IN_REFUSED). */
    public data object Refused : GoogleSignInOutcome

    /** The server's Google sign-in is not available (ERR_SIGN_IN_UNAVAILABLE). */
    public data object Unavailable : GoogleSignInOutcome

    /** The server issued a session but it could not be stored: sign in again. */
    public data object StorageFailed : GoogleSignInOutcome

    /**
     * Any other failure. The ID token is never sent again: signing in again
     * asks Google for a new one, with a new nonce.
     */
    public data class Failed(val error: IdentityError) : GoogleSignInOutcome
}
