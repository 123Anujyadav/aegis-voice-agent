package com.callscreen.app.di

import android.app.Activity
import android.content.Context
import com.callscreen.BuildConfig
import com.callscreen.app.identity.CredentialManagerGoogleSource
import com.callscreen.app.identity.CredentialStateClearer
import com.callscreen.core.auth.AccessTokenProofs
import com.callscreen.core.auth.AccountDeletionOutcome
import com.callscreen.core.auth.EdgeApiClient
import com.callscreen.core.auth.EnrolOutcome
import com.callscreen.core.auth.GoogleCredentialSource
import com.callscreen.core.auth.GoogleSignInOutcome
import com.callscreen.core.auth.SessionEndCause
import com.callscreen.core.auth.SessionState
import com.callscreen.core.auth.SignOutOutcome
import com.callscreen.core.auth.GoogleNonceRequest
import com.callscreen.core.auth.GoogleSignInNonces
import com.callscreen.core.auth.IdentityAuthenticator
import com.callscreen.core.datastore.session.DataStoreBlobStore
import com.callscreen.core.datastore.session.EncryptedSessionStore
import com.callscreen.core.datastore.session.KeystoreSessionKey
import com.callscreen.core.network.identity.DeviceProofs
import com.callscreen.core.network.identity.IdentityClient
import com.callscreen.core.network.identity.IdentityError
import com.callscreen.core.network.identity.IdentityResult
import com.callscreen.core.network.identity.IntegrityTokens
import com.callscreen.core.network.identity.OtpChallenge
import com.callscreen.core.network.identity.ProofClock
import com.callscreen.core.security.dpop.DpopProofFactory
import com.callscreen.core.security.dpop.DeviceProofKey
import com.callscreen.core.security.dpop.GoogleNonce
import com.callscreen.core.security.dpop.KeystoreProofKeys
import com.callscreen.core.security.integrity.GooglePlayIntegritySource
import com.callscreen.core.security.integrity.PlayIntegrityTokens
import com.callscreen.app.session.AccountSignOut
import com.callscreen.feature.onboarding.GoogleSignInService
import com.callscreen.feature.onboarding.PhoneVerificationService
import com.callscreen.feature.settings.AccountDeletionService
import com.callscreen.feature.settings.SignOutService
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.android.qualifiers.ApplicationContext
import dagger.hilt.components.SingletonComponent
import javax.inject.Singleton
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.launch

/**
 * The app's one identity flow. There is exactly one [IdentityAuthenticator]
 * per process, so its single-flight refresh lock covers every caller.
 * [authenticator] is null when BuildConfig.IDENTITY_BASE_URL is unset or not
 * an https origin: sign-in is then unavailable, and no host is assumed.
 */
public class IdentityGraph(public val authenticator: IdentityAuthenticator?)

/**
 * edge-api's protected routes. [client] is null when sign-in is unavailable
 * or BuildConfig.EDGE_API_BASE_URL is unset or not an https origin: protected
 * requests are then unavailable, and no host is assumed.
 */
public class EdgeGraph(public val client: EdgeApiClient?)

/**
 * The device key, shared by identity's and edge-api's proofs, which must both
 * come from the key the session is bound to. It is created in Android
 * Keystore on first use, inside a client call on the IO dispatcher, never on
 * the main thread, and destroyed only after a confirmed account deletion.
 *
 * Every proof is dated by [clock] (F1): the device clock, corrected from
 * identity's answers when it refuses a proof (IdentityClient), so identity's
 * and edge-api's proofs both carry the corrected time.
 */
internal class DeviceKey(
    val clock: ProofClock = ProofClock(),
    val holder: DeviceProofKey = DeviceProofKey(KeystoreProofKeys()) { DpopProofFactory(it, nowSeconds = clock::nowSeconds) },
) {
    val proofs: DpopProofFactory get() = holder.proofs()
}

@Module
@InstallIn(SingletonComponent::class)
internal object IdentityModule {

    @Provides
    @Singleton
    fun deviceKey(): DeviceKey = DeviceKey()

    @Provides
    @Singleton
    fun googleSignInGraph(@ApplicationContext context: Context): GoogleSignInGraph {
        val clientId = EndpointConfig.googleServerClientId(BuildConfig.GOOGLE_SERVER_CLIENT_ID) ?: return GoogleSignInGraph(null, null)
        return GoogleSignInGraph(clientId, CredentialStateClearer.of(context))
    }

    @Provides
    @Singleton
    fun identityGraph(@ApplicationContext context: Context, key: DeviceKey, google: GoogleSignInGraph): IdentityGraph {
        val origin = EndpointConfig.httpsOrigin(BuildConfig.IDENTITY_BASE_URL) ?: return IdentityGraph(null)
        val http = EndpointConfig.httpClient(origin, BuildConfig.IDENTITY_CERT_PINS) ?: return IdentityGraph(null)
        val client = IdentityClient(
            origin,
            DeviceProofs { method, htu -> key.proofs.proof(method, htu) },
            integrityTokens(context),
            http,
            proofClock = key.clock,
        )
        val store = EncryptedSessionStore(KeystoreSessionKey(), DataStoreBlobStore(context))
        // A confirmed deletion destroys the device key: the next sign-in from
        // this phone enrols a new one (docs/phase19/ACCOUNT-DELETION.md R3).
        // Google sign-in's nonce comes from the same key that signs the
        // proofs above; with no Google client id configured there are no
        // nonces, and Google sign-in reports itself not configured. Signing
        // out clears Credential Manager's state (ADR-0035), and so does any
        // other loss of the session (google.clearOnSessionLoss).
        val authenticator = IdentityAuthenticator(
            client,
            store,
            onAccountDeleted = key.holder::discard,
            googleNonces = google.nonces { key.proofs },
            onSignedOut = { google.clearCredentialState() },
            // F1: the key's thumbprint now, to recognise a confirmed key change.
            deviceKeyThumbprint = { key.proofs.jwk.thumbprint },
        )
        google.clearOnSessionLoss(authenticator.sessionState, CoroutineScope(SupervisorJob() + Dispatchers.Default))
        return IdentityGraph(authenticator)
    }

    @Provides
    @Singleton
    fun edgeGraph(identity: IdentityGraph, key: DeviceKey): EdgeGraph {
        val auth = identity.authenticator ?: return EdgeGraph(null)
        val origin = EndpointConfig.httpsOrigin(BuildConfig.EDGE_API_BASE_URL) ?: return EdgeGraph(null)
        val http = EndpointConfig.httpClient(origin, BuildConfig.EDGE_API_CERT_PINS) ?: return EdgeGraph(null)
        return EdgeGraph(EdgeApiClient(origin, auth, AccessTokenProofs { method, htu, token -> key.proofs.proof(method, htu, token) }, http))
    }

    @Provides
    fun phoneVerification(graph: IdentityGraph): PhoneVerificationService {
        val auth = graph.authenticator ?: return NotConfigured
        return object : PhoneVerificationService {
            override val isConfigured: Boolean = true
            override suspend fun requestCode(msisdn: String): IdentityResult<OtpChallenge> = auth.requestCode(msisdn)
            override suspend fun enrol(requestId: String, code: String): EnrolOutcome = auth.enrol(requestId, code)
        }
    }

    /**
     * Settings' sign-out. A singleton over the identity flow, found lazily
     * off the main thread; its confirmed sign-outs run in a scope that
     * outlives any screen (A4 review M1), and it holds no Activity (M2).
     */
    @Provides
    @Singleton
    fun signOut(graph: dagger.Lazy<IdentityGraph>): SignOutService =
        AccountSignOut(CoroutineScope(SupervisorJob() + Dispatchers.Default)) { graph.get().authenticator }

    @Provides
    fun googleSignIn(graph: IdentityGraph, google: GoogleSignInGraph, signOut: SignOutService): GoogleSignInService =
        googleSignInService(graph.authenticator?.let { auth -> auth::signInWithGoogle }, google) {
            signOut.signOut() is SignOutOutcome.SignedOut
        }

    @Provides
    fun accountDeletion(graph: IdentityGraph, google: GoogleSignInGraph): AccountDeletionService {
        val auth = graph.authenticator ?: return NoAccounts
        return accountDeletionService(auth::isSignedIn, auth::deleteAccount, google::clearCredentialState)
    }

    /**
     * Play Integrity tokens bound to each proof (ADR-0031), when
     * BuildConfig.PLAY_INTEGRITY_CLOUD_PROJECT_NUMBER is configured. Otherwise
     * none: the request carries no Integrity-Token, and identity records the
     * session as unverified. A missing or failed token is never treated as a
     * verified device.
     */
    private fun integrityTokens(context: Context): IntegrityTokens =
        EndpointConfig.integrityTokens(BuildConfig.PLAY_INTEGRITY_CLOUD_PROJECT_NUMBER) { project ->
            val tokens = PlayIntegrityTokens(GooglePlayIntegritySource(context, project))
            tokens::tokenFor
        }

    /** Sign-in in a build with no identity server: nothing is ever sent. */
    private object NotConfigured : PhoneVerificationService {
        override val isConfigured: Boolean = false
        override suspend fun requestCode(msisdn: String): IdentityResult<OtpChallenge> =
            IdentityResult.Failure(IdentityError.TemporarilyUnavailable)
        override suspend fun enrol(requestId: String, code: String): EnrolOutcome =
            EnrolOutcome.Failed(IdentityError.TemporarilyUnavailable)
    }

    /** Deletion in a build with no identity server: there is no account, and nothing is ever sent. */
    private object NoAccounts : AccountDeletionService {
        override val isConfigured: Boolean = false
        override suspend fun isSignedIn(): Boolean = false
        override suspend fun deleteAccount(): AccountDeletionOutcome = AccountDeletionOutcome.NotSignedIn
    }
}

/**
 * Google sign-in in this build. [serverClientId] is the server (web) OAuth
 * client id from BuildConfig.GOOGLE_SERVER_CLIENT_ID, or null when it is unset
 * or malformed: Google sign-in is then off, and Credential Manager is never
 * asked anything, not even to clear its state.
 */
public class GoogleSignInGraph internal constructor(
    internal val serverClientId: String?,
    private val clearer: CredentialStateClearer?,
) {
    public val isConfigured: Boolean get() = serverClientId != null

    /**
     * Google sign-in's nonces from [proofs] (the factory that signs every
     * identity proof), or null when Google sign-in is off: the authenticator
     * then answers NotConfigured without asking Google or the server anything.
     */
    internal fun nonces(proofs: () -> DpopProofFactory): GoogleSignInNonces? =
        if (isConfigured) googleSignInNonces(proofs) else null

    /**
     * The credential source for one sign-in, bound to [activity] (Credential
     * Manager shows its sheet over it), or null when Google sign-in is off.
     */
    public fun credentialSource(activity: Activity): GoogleCredentialSource? {
        val clientId = serverClientId ?: return null
        return CredentialManagerGoogleSource(clientId, CredentialManagerGoogleSource.requester(activity))
    }

    /** Best effort, bounded; see [CredentialStateClearer]. Nothing happens when Google sign-in is off. */
    public suspend fun clearCredentialState() {
        clearer?.clear()
    }

    /**
     * Clears Credential Manager's state whenever the session is lost in a
     * way no sign-out or deletion flow clears after: the server ended it
     * (another phone signed out everywhere, or the account was deleted
     * elsewhere), or this phone's stored session could not be read or kept
     * (A3 review L5). A revoke-all or deletion that finds its session already
     * ended also publishes SESSION_ENDED, so that case is cleared twice:
     * harmless, as clearing is idempotent and bounded. Nothing when Google
     * sign-in is off. Runs in [scope] for as long as the identity flow
     * exists.
     *
     * The starting state is read before [scope] runs anything, so a change
     * published while the watcher is being scheduled still counts (A4 review
     * L4a). A StateFlow keeps only the latest value: a lost session replaced
     * at once by another state (another reader finding no session) may go
     * unseen. The Google sheet always offers the account chooser for this
     * app's button, so a missed clear is not a silent sign-in.
     */
    internal fun clearOnSessionLoss(state: StateFlow<SessionState>, scope: CoroutineScope): Job? {
        clearer ?: return null
        val initial = state.value
        return scope.launch {
            var previous = initial
            state.collect { current ->
                if (sessionLost(previous, current)) clearCredentialState()
                previous = current
            }
        }
    }

    internal companion object {
        /** The ends of a session that no sign-out or deletion flow already clears after. */
        private val LOST = setOf(
            SessionEndCause.SESSION_ENDED,
            SessionEndCause.STORED_SESSION_UNRECOVERABLE,
            SessionEndCause.STORAGE_FAILED,
        )

        fun sessionLost(previous: SessionState, current: SessionState): Boolean =
            current != previous && current is SessionState.SignedOut && current.cause in LOST
    }
}

/**
 * Onboarding's "Continue with Google" (ADR-0035): on only when this build has
 * both an identity server ([signInWithGoogle], the authenticator's) and a
 * Google client id ([google]). Otherwise it says so, and nothing is asked of
 * Google or any server.
 */
internal fun googleSignInService(
    signInWithGoogle: (suspend (GoogleCredentialSource) -> GoogleSignInOutcome)?,
    google: GoogleSignInGraph,
    /** Signs out the session already on this phone (Settings' sign-out, which outlives the screen). */
    signOut: suspend () -> Boolean = { false },
): GoogleSignInService {
    if (signInWithGoogle == null || !google.isConfigured) return GoogleSignInNotConfigured
    return object : GoogleSignInService {
        override val isConfigured: Boolean = true
        override suspend fun signIn(activity: Activity): GoogleSignInOutcome {
            val source = google.credentialSource(activity) ?: return GoogleSignInOutcome.NotConfigured
            return signInWithGoogle(source)
        }

        override suspend fun signOut(): Boolean = signOut()
    }
}

/** Google sign-in in a build without it: nothing is ever asked or sent. */
private object GoogleSignInNotConfigured : GoogleSignInService {
    override val isConfigured: Boolean = false
    override suspend fun signIn(activity: Activity): GoogleSignInOutcome = GoogleSignInOutcome.NotConfigured
    override suspend fun signOut(): Boolean = false
}

/**
 * Account deletion for the settings screen. Once the account is erased, or
 * the server says the session had already ended, the session is gone from
 * this phone, so Credential Manager's state is cleared too, as on sign-out
 * (A2 review L2): the next person is offered the account chooser.
 */
internal fun accountDeletionService(
    signedIn: suspend () -> Boolean,
    delete: suspend () -> AccountDeletionOutcome,
    clearState: suspend () -> Unit,
): AccountDeletionService = object : AccountDeletionService {
    override val isConfigured: Boolean = true
    override suspend fun isSignedIn(): Boolean = signedIn()
    override suspend fun deleteAccount(): AccountDeletionOutcome {
        val outcome = delete()
        if (outcome == AccountDeletionOutcome.Deleted || outcome == AccountDeletionOutcome.SessionEnded) clearState()
        return outcome
    }
}

/**
 * Google sign-in's nonces (ADR-0035 D35.4), each from a fresh seed and the
 * thumbprint of the key [proofs] returns: the SAME factory that signs every
 * identity proof, so the server's recomputation from the proof's key matches.
 * The factory is read on each call, after the key exists or is created.
 */
internal fun googleSignInNonces(proofs: () -> DpopProofFactory): GoogleSignInNonces = GoogleSignInNonces {
    val seed = GoogleNonce.newSeed()
    GoogleNonceRequest(GoogleNonce.of(proofs(), seed), seed)
}
