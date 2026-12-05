package com.callscreen.core.auth

import com.callscreen.core.datastore.session.EncryptedSessionStore
import com.callscreen.core.datastore.session.StoredSession
import com.callscreen.core.datastore.session.StoredSessionResult
import com.callscreen.core.network.identity.IdentityClient
import com.callscreen.core.network.identity.IdentityError
import com.callscreen.core.network.identity.IdentityResult
import com.callscreen.core.network.identity.IssuedTokens
import com.callscreen.core.network.identity.OtpChallenge
import java.security.SecureRandom
import kotlin.coroutines.cancellation.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

/** Whether a valid access token is available. toString never shows a token. */
public sealed interface AuthState {
    public class Authenticated(public val accessToken: String) : AuthState {
        override fun toString(): String = "Authenticated(accessToken=<redacted>)"
    }

    /** No usable session: the user must sign in. */
    public data class SignedOut(val reason: SignedOutReason) : AuthState

    /**
     * The session is kept, but a fresh token could not be obtained now
     * (offline, the server unavailable, rate limited). Retry later.
     */
    public data class Unavailable(val error: IdentityError) : AuthState
}

public enum class SignedOutReason {
    /** Nothing was ever stored on this device. */
    NOT_SIGNED_IN,

    /** The server ended the session (expired, revoked, or the device key no longer matches). */
    SESSION_ENDED,

    /** The stored session could not be opened safely and was cleared. */
    STORED_SESSION_UNRECOVERABLE,

    /** New tokens were issued but could not be stored, so the session cannot continue. */
    STORAGE_FAILED,
}

/** The outcome of entering a code. */
public sealed interface EnrolOutcome {
    public data object Enrolled : EnrolOutcome
    public data class Failed(val error: IdentityError) : EnrolOutcome

    /** The server enrolled the device but the session could not be stored: request a new code. */
    public data object StorageFailed : EnrolOutcome
}

/** The outcome of deleting the account (docs/phase19/ACCOUNT-DELETION.md). */
public sealed interface AccountDeletionOutcome {
    /** The server confirmed the erasure (204), and the session was removed from this phone. */
    public data object Deleted : AccountDeletionOutcome

    /** No usable session on this phone: nothing was sent. */
    public data object NotSignedIn : AccountDeletionOutcome

    /**
     * The server refused the session (ended or revoked): nothing was erased by
     * this request. The session was removed from this phone; signing in again
     * is needed to delete the account.
     */
    public data object SessionEnded : AccountDeletionOutcome

    /**
     * No confirmation. The session is kept. After [IdentityError.Network] the
     * request may have reached the server: trying again with the same session
     * is answered as a success if it did.
     */
    public data class Failed(val error: IdentityError) : AccountDeletionOutcome
}

/** The outcome of signing out on this phone (OD-14 option B; ADR-0035 D35.9). */
public sealed interface SignOutOutcome {
    /**
     * Signed out on this phone: the session is removed, whatever the server
     * answered (owner decision Q2). [serverConfirmed] is true when the server
     * ended the session (204) or had already ended it (ERR_INVALID_TOKEN);
     * false when it could not be reached or refused the request, and then the
     * server session ends at its own expiry (at most 24 hours), or by signing
     * out of all devices from another phone.
     */
    public data class SignedOut(val serverConfirmed: Boolean) : SignOutOutcome

    /** No usable session on this phone: nothing was sent. */
    public data object NotSignedIn : SignOutOutcome
}

/** The outcome of signing out of every device of the account. */
public sealed interface RevokeAllOutcome {
    /** The server confirmed (204): every session of the account ended, and this phone is signed out. */
    public data object SignedOutEverywhere : RevokeAllOutcome

    /**
     * The server refused this session (already ended, for example by another
     * device's sign-out). It was removed from this phone; whether the other
     * devices are signed out is NOT known.
     */
    public data object SessionEnded : RevokeAllOutcome

    /** No usable session on this phone: nothing was sent. */
    public data object NotSignedIn : RevokeAllOutcome

    /**
     * No confirmation, after the bounded retries: nothing is known to be
     * signed out, and the session is KEPT on this phone (owner decision Q2).
     */
    public data class Failed(val error: IdentityError) : RevokeAllOutcome
}

/**
 * How often a sign-out request is tried (owner decision, A2): up to
 * `delaysMillis.size + 1` attempts, waiting each delay in turn before the next,
 * within [deadlineMillis] in all. Every attempt, the first included, gets the
 * time left in that budget as its own HTTP timeout, so none runs past the
 * deadline; a retry whose backoff would reach it is not started. A retry may
 * start with little of the budget left; it is cut off when the budget ends.
 * Only a failure that may pass is retried: no answer (a timed-out attempt
 * included), ERR_TEMPORARILY_UNAVAILABLE, or an unexpected server error (5xx).
 *
 * The budget covers all of the sign-out's own work (OD-12 Android finding
 * 5): it runs from when the sign-out holds the identity lock, so reading the
 * stored session, settling a pending refresh (at most half of it; its proof,
 * any Play Integrity token and the legacy fallback included) and every
 * attempt (its proof included) all come out of it, and nothing is sent once
 * it is spent. Not in it:
 * - waiting for the lock, which a token refresh already in progress holds
 *   (a refresh without a deadline: up to its own call timeout, plus any
 *   integrity token); whether the budget should start before the lock is an
 *   owner decision, as it would change the outcome;
 * - the store's own reads and writes are counted but not cut off: a Keystore
 *   that never answers them holds the sign-out;
 * - the local steps after it: clearing this phone's session, which must
 *   always happen (owner decision Q2), and the sign-out hook.
 */
public class SignOutRetry(
    public val delaysMillis: List<Long> = listOf(1_000L, 2_000L),
    public val deadlineMillis: Long = 20_000L,
) {
    init {
        require(deadlineMillis > 0) { "deadlineMillis must be positive" }
        require(delaysMillis.all { it >= 0 }) { "delaysMillis must not be negative" }
    }
}

/**
 * The identity flow over the HTTP client and the encrypted session store.
 *
 * - **Refresh is single-flight.** Every token read and refresh runs under one
 *   lock, and the store is re-read after the lock is acquired. Two concurrent
 *   refreshes would present one refresh token twice, and identity treats the
 *   second presentation of a superseded token as reuse and revokes the
 *   session (#135).
 * - **Fail closed.** A session the server ended, a stored session that cannot
 *   be opened, or tokens that cannot be stored all lead to SignedOut, and the
 *   store is cleared. A transient failure (offline, server unavailable, an
 *   unexpected response) keeps the stored session AND its refresh operation
 *   id: the server may have rotated the refresh token before the answer was
 *   lost, and the next refresh, with the same id and the same token, recovers
 *   new tokens instead of being treated as reuse (ADR-0039).
 * - **A refused proof is not a sign-out** (F1, owner decision of 2026-11-20).
 *   ERR_INVALID_DPOP_PROOF on refresh keeps the session (AuthState.Unavailable),
 *   unless the device key has CONFIRMABLY changed: the session's stored key
 *   thumbprint differs from the key's thumbprint now. Clock skew is corrected
 *   by the client (ProofClock) before a refusal reaches here.
 * - **No policy is invented.** The only timing rule is refreshing an access
 *   token within [REFRESH_MARGIN_SECONDS] of the expiry the server reported,
 *   which matches the server's 60 s clock-skew allowance. Session lifetime and
 *   backoff remain owner decisions.
 * - **Nothing is logged.**
 * - **[sessionState] follows the store.** It is updated, under the same lock,
 *   whenever the store is read, written or cleared. It routes the app; it
 *   never authorises anything.
 */
public class IdentityAuthenticator(
    private val client: IdentityClient,
    private val store: EncryptedSessionStore,
    private val nowSeconds: () -> Long = { System.currentTimeMillis() / 1000 },
    private val io: CoroutineDispatcher = Dispatchers.IO,
    /**
     * Runs once the server has CONFIRMED a deletion (204), after the session
     * is cleared, under the same lock, on [io]. The app destroys the device
     * key here (core:security DeviceProofKey.discard). It never runs on any
     * other outcome: the key is what a retry of an unconfirmed deletion needs.
     * A failure in it does not change the outcome, which the server decided.
     */
    private val onAccountDeleted: () -> Unit = {},
    /**
     * Google sign-in's nonces, from the same device key that signs the proofs
     * (GoogleSignIn.kt). Null: this build has no Google sign-in.
     */
    private val googleNonces: GoogleSignInNonces? = null,
    /**
     * Runs after a sign-out leaves this phone signed out (logout, or a
     * revoke-all the server confirmed or refused as ended), outside the lock.
     * The app clears Credential Manager's state here (ADR-0035 D35.9; A3). A
     * failure in it does not change the outcome. The device key is kept (Q3).
     */
    private val onSignedOut: suspend () -> Unit = {},
    private val signOutRetry: SignOutRetry = SignOutRetry(),
    private val sleep: suspend (Long) -> Unit = { delay(it) },
    private val elapsedMillis: () -> Long = { System.nanoTime() / 1_000_000 },
    /**
     * The RFC 7638 thumbprint of the device key proofs are signed with now,
     * or null when it cannot be read. Stored with every new session, and
     * compared after a refused refresh proof (F1). The default knows none, so
     * a refused proof never ends a session.
     */
    private val deviceKeyThumbprint: () -> String? = { null },
    /** New refresh operation ids (ADR-0039): 16 random bytes as 32 lowercase hex characters. */
    private val operationIds: () -> String = { randomOperationId() },
) {
    private val lock = Mutex()
    private val session = MutableStateFlow<SessionState>(SessionState.Unknown)

    /** Whether a session is stored on this phone (see [SessionState]). Observing it sends nothing. */
    public val sessionState: StateFlow<SessionState> = session.asStateFlow()

    /** Requests a code for [msisdn]. */
    public suspend fun requestCode(msisdn: String): IdentityResult<OtpChallenge> =
        withContext(io) { client.requestOtp(msisdn) }

    /** Enters [code] for [requestId]: enrols this device and stores the session. */
    public suspend fun enrol(requestId: String, code: String): EnrolOutcome = lock.withLock {
        withContext(io) {
            when (val result = client.enrol(requestId, code)) {
                is IdentityResult.Failure -> EnrolOutcome.Failed(result.error)
                is IdentityResult.Success -> {
                    val tokens = result.value
                    val sessionId = tokens.sessionId ?: return@withContext EnrolOutcome.Failed(IdentityError.UnexpectedResponse(200))
                    val stored = StoredSession(
                        sessionId, tokens.accessToken, tokens.refreshToken, nowSeconds() + tokens.expiresInSeconds,
                        deviceKeyThumbprint = currentThumbprint(),
                    )
                    if (persist(stored)) {
                        session.value = SessionState.SignedIn
                        EnrolOutcome.Enrolled
                    } else {
                        session.value = SessionState.SignedOut(SessionEndCause.STORAGE_FAILED)
                        EnrolOutcome.StorageFailed
                    }
                }
            }
        }
    }

    /** A valid access token, refreshing it first if it is about to expire. */
    public suspend fun accessToken(): AuthState = lock.withLock {
        withContext(io) {
            when (val read = readStore()) {
                StoredSessionResult.Absent -> AuthState.SignedOut(SignedOutReason.NOT_SIGNED_IN)
                StoredSessionResult.Unrecoverable -> AuthState.SignedOut(SignedOutReason.STORED_SESSION_UNRECOVERABLE)
                is StoredSessionResult.Present ->
                    if (nowSeconds() < read.session.accessTokenExpiresAtEpochSeconds - REFRESH_MARGIN_SECONDS) {
                        AuthState.Authenticated(read.session.accessToken)
                    } else {
                        refresh(read.session)
                    }
            }
        }
    }

    /**
     * The access token after a resource server refused [rejectedAccessToken]
     * as invalid. Under the same lock as [accessToken]:
     * - if the stored token is still the rejected one, it is refreshed now,
     *   whatever its reported expiry;
     * - if another caller already rotated it, the current token is returned
     *   without refreshing again.
     * A caller retries its request at most once with the result.
     */
    public suspend fun refreshAfterRejection(rejectedAccessToken: String): AuthState = lock.withLock {
        withContext(io) {
            when (val read = readStore()) {
                StoredSessionResult.Absent -> AuthState.SignedOut(SignedOutReason.NOT_SIGNED_IN)
                StoredSessionResult.Unrecoverable -> AuthState.SignedOut(SignedOutReason.STORED_SESSION_UNRECOVERABLE)
                is StoredSessionResult.Present ->
                    if (read.session.accessToken == rejectedAccessToken) refresh(read.session) else AuthState.Authenticated(read.session.accessToken)
            }
        }
    }

    /** Whether a session is stored on this phone and can be opened. Nothing is sent. */
    public suspend fun isSignedIn(): Boolean = lock.withLock {
        withContext(io) { readStore() is StoredSessionResult.Present }
    }

    /**
     * Deletes the account, on every device, with the stored session. Under the
     * same lock as refresh, so the refresh token presented is the current one.
     * The session is removed from this phone only after the server confirms
     * (204), or when the server says it has ended; on any other failure it is
     * kept, so the request can be retried.
     */
    public suspend fun deleteAccount(): AccountDeletionOutcome = lock.withLock {
        withContext(io) {
            val read = (readStore() as? StoredSessionResult.Present)?.session
                ?: return@withContext AccountDeletionOutcome.NotSignedIn
            val stored = when (val settled = settle(read, timeoutMillis = null)) {
                is Settled.Ready -> settled.session
                is Settled.Unresolved -> return@withContext AccountDeletionOutcome.Failed(settled.error)
                is Settled.Gone -> return@withContext AccountDeletionOutcome.SessionEnded
            }
            when (val result = client.deleteAccount(stored.sessionId, stored.refreshToken)) {
                is IdentityResult.Success -> {
                    // Erased on the server: a session left behind only fails its next refresh.
                    clearDurably()
                    session.value = SessionState.SignedOut(SessionEndCause.ACCOUNT_DELETED)
                    runCatching { onAccountDeleted() }
                    AccountDeletionOutcome.Deleted
                }
                is IdentityResult.Failure -> if (result.error == IdentityError.SessionEnded) {
                    clearDurably()
                    session.value = SessionState.SignedOut(SessionEndCause.SESSION_ENDED)
                    AccountDeletionOutcome.SessionEnded
                } else {
                    AccountDeletionOutcome.Failed(result.error)
                }
            }
        }
    }

    /**
     * Signs in, or signs up, with Google (ADR-0035 D35.4).
     *
     * 1. Refused at once, sending nothing, if a session is already stored
     *    (owner decision: it is never replaced; sign out first).
     * 2. A fresh nonce for this device's key is made (a new seed every call).
     * 3. [credentials] asks Google for an ID token, OUTSIDE the lock: the
     *    Google sheet can stay open for minutes, and refresh must not wait.
     * 4. Under the lock, with the store read again (a session stored meanwhile
     *    is AlreadySignedIn), the token is exchanged and the session stored as
     *    at OTP sign-in.
     *
     * The ID token is single-use on the server, so nothing here resends it:
     * after any failure, calling this again asks Google for a new one.
     */
    public suspend fun signInWithGoogle(credentials: GoogleCredentialSource): GoogleSignInOutcome {
        val nonces = googleNonces ?: return GoogleSignInOutcome.NotConfigured
        if (isSignedIn()) return GoogleSignInOutcome.AlreadySignedIn
        val request = try {
            withContext(io) { nonces.create() }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // The device key could not be created or read: nothing was asked or sent.
            return GoogleSignInOutcome.Failed(IdentityError.DeviceProofUnavailable)
        }
        val idToken = when (val credential = credentials.idToken(request.nonce)) {
            is GoogleCredentialResult.Token -> credential.idToken
            GoogleCredentialResult.Cancelled -> return GoogleSignInOutcome.Cancelled
            GoogleCredentialResult.NoCredential -> return GoogleSignInOutcome.NoGoogleAccount
            GoogleCredentialResult.Unavailable -> return GoogleSignInOutcome.CredentialUnavailable
        }
        return lock.withLock {
            withContext(io) {
                if (readStore() is StoredSessionResult.Present) return@withContext GoogleSignInOutcome.AlreadySignedIn
                when (val result = client.signInWithGoogle(idToken, request.seed)) {
                    is IdentityResult.Failure -> when (result.error) {
                        IdentityError.SignInRefused -> GoogleSignInOutcome.Refused
                        IdentityError.SignInUnavailable -> GoogleSignInOutcome.Unavailable
                        else -> GoogleSignInOutcome.Failed(result.error)
                    }
                    is IdentityResult.Success -> {
                        val tokens = result.value
                        val sessionId = tokens.sessionId ?: return@withContext GoogleSignInOutcome.Failed(IdentityError.UnexpectedResponse(200))
                        val stored = StoredSession(
                            sessionId, tokens.accessToken, tokens.refreshToken, nowSeconds() + tokens.expiresInSeconds,
                            deviceKeyThumbprint = currentThumbprint(),
                        )
                        if (persist(stored)) {
                            session.value = SessionState.SignedIn
                            GoogleSignInOutcome.SignedIn
                        } else {
                            session.value = SessionState.SignedOut(SessionEndCause.STORAGE_FAILED)
                            GoogleSignInOutcome.StorageFailed
                        }
                    }
                }
            }
        }
    }

    /**
     * Signs out on this phone, and asks the server to end the session
     * (POST /v1/session/logout; OD-14 option B).
     *
     * Under the same lock as refresh, so the refresh token presented is the
     * current one and stays current across the retries ([SignOutRetry]); each
     * attempt carries a fresh proof, and a retry after a lost answer is
     * answered 204 again. Whatever the server answers, the session is then
     * removed from this phone (owner decision Q2), [sessionState] becomes
     * SIGNED_OUT_ON_THIS_DEVICE (or SIGNED_OUT_ON_THIS_DEVICE_UNCONFIRMED when
     * the server did not confirm, so the notice can say so: owner decision
     * O-A), and [onSignedOut] runs. The device key is kept (Q3).
     */
    public suspend fun signOut(): SignOutOutcome {
        val outcome = lock.withLock {
            val signedOut = withContext(io) {
                // The budget runs from here, under the lock: reading the store counts (finding 5).
                val start = elapsedMillis()
                val read = (readStore() as? StoredSessionResult.Present)?.session
                    ?: return@withContext SignOutOutcome.NotSignedIn
                val stored = when (val settled = settle(read, settleBudgetMillis(start))) {
                    is Settled.Ready -> settled.session
                    // Unresolved: the stored token may be superseded, and sending it
                    // would be reuse. This phone is signed out anyway (Q2), unconfirmed.
                    is Settled.Unresolved -> {
                        clearDurably()
                        return@withContext SignOutOutcome.SignedOut(serverConfirmed = false)
                    }
                    // Confirmed only when identity said the session had ended.
                    is Settled.Gone -> return@withContext SignOutOutcome.SignedOut(serverConfirmed = settled.serverEnded)
                }
                val result = withSignOutRetry(start) { timeout -> client.logout(stored.sessionId, stored.refreshToken, timeout) }
                val confirmed = result is IdentityResult.Success ||
                    (result is IdentityResult.Failure && result.error == IdentityError.SessionEnded)
                clearDurably()
                SignOutOutcome.SignedOut(confirmed)
            }
            // Published from the caller's context, as before A2, still under the lock.
            if (signedOut is SignOutOutcome.SignedOut) {
                val cause = if (signedOut.serverConfirmed) SessionEndCause.SIGNED_OUT_ON_THIS_DEVICE else SessionEndCause.SIGNED_OUT_ON_THIS_DEVICE_UNCONFIRMED
                session.value = SessionState.SignedOut(cause)
            }
            signedOut
        }
        if (outcome is SignOutOutcome.SignedOut) afterSignOut()
        return outcome
    }

    /**
     * Signs out of every device of the account (POST /v1/session/revoke-all),
     * this one included, under the same lock and retries as [signOut].
     *
     * Success only when the server confirms (204, owner decision Q2): the
     * session is then removed from this phone, [sessionState] becomes
     * SIGNED_OUT_EVERYWHERE, and [onSignedOut] runs. A session the server
     * refuses as ended is removed too, but reported as [RevokeAllOutcome.SessionEnded]:
     * whether the other devices are signed out is not known. Any other failure
     * keeps the session and reports [RevokeAllOutcome.Failed].
     */
    public suspend fun signOutEverywhere(): RevokeAllOutcome {
        val outcome = lock.withLock {
            val revoked = withContext(io) {
                val start = elapsedMillis()
                val read = (readStore() as? StoredSessionResult.Present)?.session
                    ?: return@withContext RevokeAllOutcome.NotSignedIn
                val stored = when (val settled = settle(read, settleBudgetMillis(start))) {
                    is Settled.Ready -> settled.session
                    is Settled.Unresolved -> return@withContext RevokeAllOutcome.Failed(settled.error)
                    is Settled.Gone -> return@withContext RevokeAllOutcome.SessionEnded
                }
                when (val result = withSignOutRetry(start) { timeout -> client.revokeAll(stored.sessionId, stored.refreshToken, timeout) }) {
                    is IdentityResult.Success -> {
                        clearDurably()
                        RevokeAllOutcome.SignedOutEverywhere
                    }
                    is IdentityResult.Failure -> if (result.error == IdentityError.SessionEnded) {
                        clearDurably()
                        RevokeAllOutcome.SessionEnded
                    } else {
                        RevokeAllOutcome.Failed(result.error)
                    }
                }
            }
            // Published from the caller's context, as signOut does, still under the lock.
            when (revoked) {
                RevokeAllOutcome.SignedOutEverywhere -> session.value = SessionState.SignedOut(SessionEndCause.SIGNED_OUT_EVERYWHERE)
                RevokeAllOutcome.SessionEnded -> session.value = SessionState.SignedOut(SessionEndCause.SESSION_ENDED)
                else -> Unit
            }
            revoked
        }
        if (outcome == RevokeAllOutcome.SignedOutEverywhere || outcome == RevokeAllOutcome.SessionEnded) afterSignOut()
        return outcome
    }

    /** [onSignedOut], outside the lock; a failure in it changes nothing. */
    private suspend fun afterSignOut() {
        try {
            onSignedOut()
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // Best effort: the phone is signed out whatever clearing other state did.
        }
    }

    /**
     * [call], retried per [signOutRetry] while it fails in a way that may pass.
     * Each call signs a fresh proof (IdentityClient never resends one), and is
     * given the time left in the budget as its own timeout, so no attempt runs
     * past [SignOutRetry.deadlineMillis]: a retry is not started if its backoff
     * would reach the deadline, or once none of the budget is left. The budget
     * runs from [start], so time spent reading the store and settling a
     * pending refresh counts. With none left, nothing is sent: no answer.
     */
    private suspend fun <T> withSignOutRetry(start: Long, call: (timeoutMillis: Long) -> IdentityResult<T>): IdentityResult<T> {
        fun remaining(): Long = remainingMillis(start)
        if (remaining() <= 0) return IdentityResult.Failure(IdentityError.Network)
        var result = call(remaining())
        for (wait in signOutRetry.delaysMillis) {
            if (result !is IdentityResult.Failure || !mayPass(result.error)) return result
            if (remaining() - wait <= 0) return result
            sleep(wait)
            val budget = remaining()
            if (budget <= 0) return result
            result = call(budget)
        }
        return result
    }

    private fun mayPass(error: IdentityError): Boolean = when (error) {
        IdentityError.Network, IdentityError.TemporarilyUnavailable -> true
        is IdentityError.UnexpectedResponse -> error.status >= SERVER_ERROR
        else -> false
    }

    /** What settling a pending refresh left (see [settle]). */
    private sealed interface Settled {
        /** A session whose refresh token is current: present it. */
        data class Ready(val session: StoredSession) : Settled

        /**
         * A refresh is pending and could not be resolved now: the stored token
         * may be superseded, so it must not be presented (it would be reuse).
         */
        data class Unresolved(val error: IdentityError) : Settled

        /** No session is left on this phone; [serverEnded] when identity ended it. */
        data class Gone(val serverEnded: Boolean) : Settled
    }

    /**
     * [stored], with a refresh left unresolved by a lost answer settled first
     * (ADR-0039; independent review L5). If the server rotated, the stored
     * refresh token is superseded, and presenting it to deletion, logout or
     * revoke-all would be reuse (the session revoked and a false theft alarm).
     * So the pending operation is retried first, within [timeoutMillis]; with
     * no time for it, it stays unresolved and nothing is sent.
     */
    private suspend fun settle(stored: StoredSession, timeoutMillis: Long?): Settled {
        if (stored.refreshOperationId == null) return Settled.Ready(stored)
        if (timeoutMillis != null && timeoutMillis <= 0) return Settled.Unresolved(IdentityError.Network)
        return when (val state = refresh(stored, timeoutMillis)) {
            is AuthState.Authenticated ->
                (store.read() as? StoredSessionResult.Present)?.session?.let { Settled.Ready(it) } ?: Settled.Gone(serverEnded = false)
            is AuthState.SignedOut -> Settled.Gone(serverEnded = state.reason == SignedOutReason.SESSION_ENDED)
            is AuthState.Unavailable -> Settled.Unresolved(state.error)
        }
    }

    /**
     * At most half the sign-out budget goes to settling, so the sign-out
     * itself still gets time; never more than is left of the budget begun at
     * [start].
     */
    private fun settleBudgetMillis(start: Long): Long = minOf(signOutRetry.deadlineMillis / 2, remainingMillis(start))

    /** What is left of the sign-out budget begun at [start]. */
    private fun remainingMillis(start: Long): Long = signOutRetry.deadlineMillis - (elapsedMillis() - start)

    /**
     * Rotates [session]'s refresh token, as one refresh operation (ADR-0039):
     * its id is stored with the session BEFORE the request is sent and kept
     * until new tokens are stored, so every retry of an unresolved refresh,
     * across restarts, names the same operation with the same refresh token.
     */
    private suspend fun refresh(session: StoredSession, timeoutMillis: Long? = null): AuthState {
        val operation = session.refreshOperationId ?: startOperation(session)
        val deadline = timeoutMillis?.let { elapsedMillis() + it }
        var result = client.refresh(session.sessionId, session.refreshToken, operation, timeoutMillis)
        if (operation != null && result == IdentityResult.Failure(IdentityError.InvalidInput)) {
            // A server without ADR-0039 refuses the unknown field before anything
            // else (nothing rotated): try once more without it, rather than
            // treating the session as unrecoverable (independent review H1).
            result = refreshWithoutOperation(session, deadline)
        }
        return when (result) {
            is IdentityResult.Success -> {
                val t = result.value
                // The server accepted this key's proof: it is the session's key.
                val next = StoredSession(
                    session.sessionId, t.accessToken, t.refreshToken, nowSeconds() + t.expiresInSeconds,
                    deviceKeyThumbprint = session.deviceKeyThumbprint ?: currentThumbprint(),
                )
                if (persist(next)) {
                    this.session.value = SessionState.SignedIn
                    AuthState.Authenticated(t.accessToken)
                } else {
                    this.session.value = SessionState.SignedOut(SessionEndCause.STORAGE_FAILED)
                    AuthState.SignedOut(SignedOutReason.STORAGE_FAILED)
                }
            }
            is IdentityResult.Failure -> when (result.error) {
                IdentityError.SessionEnded -> signedOut(SignedOutReason.SESSION_ENDED)
                // F1: a refused proof keeps the session, unless the key confirmably changed.
                IdentityError.InvalidDeviceProof ->
                    if (deviceKeyChanged(session)) signedOut(SignedOutReason.SESSION_ENDED) else AuthState.Unavailable(result.error)
                IdentityError.InvalidInput -> signedOut(SignedOutReason.STORED_SESSION_UNRECOVERABLE)
                else -> AuthState.Unavailable(result.error)
            }
        }
    }

    /**
     * [session]'s refresh without an operation id, for a server without
     * ADR-0039. A bounded refresh (settling before a sign-out) tries it within
     * what is left before [deadline], not with a new allowance (OD-12 Android
     * finding 5); with none left there is no answer in time.
     */
    private fun refreshWithoutOperation(session: StoredSession, deadline: Long?): IdentityResult<IssuedTokens> {
        val left = deadline?.let { it - elapsedMillis() }
        if (left != null && left <= 0) return IdentityResult.Failure(IdentityError.Network)
        return client.refresh(session.sessionId, session.refreshToken, null, left)
    }

    /**
     * A new refresh operation id, stored with [session] before the refresh is
     * sent. If it cannot be made or stored, null: the refresh goes without one,
     * exactly as before ADR-0039 (a lost answer is then reuse), rather than not
     * at all. The record is not cleared on that failure: it still holds the
     * current refresh token.
     */
    private suspend fun startOperation(session: StoredSession): String? = try {
        val id = operationIds().takeIf { OPERATION_ID.matches(it) }
        if (id != null) store.write(session.copy(refreshOperationId = id))
        id
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        null
    }

    /**
     * Whether the device key has CONFIRMABLY changed since [session] was
     * stored: both thumbprints known, and different. Anything unknown is not
     * a change (F1: only a confirmed key mismatch may end the session).
     */
    private fun deviceKeyChanged(session: StoredSession): Boolean {
        val stored = session.deviceKeyThumbprint ?: return false
        val now = currentThumbprint() ?: return false
        return stored != now
    }

    private fun currentThumbprint(): String? = try {
        deviceKeyThumbprint()
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        null
    }

    /**
     * Stores [session]. If that fails, the previous record is cleared too: its
     * refresh token may already be superseded, and presenting it again would
     * be reuse.
     */
    private suspend fun persist(session: StoredSession): Boolean = withContext(NonCancellable) {
        // NonCancellable (independent AI review of #329, finding 1): this runs
        // after the server has rotated the tokens. If a cancelled caller
        // (a closed screen's scope) interrupted the write, the old, now
        // superseded refresh token would stay stored, and presenting it again
        // is reuse: the session revoked and a false theft alarm.
        try {
            store.write(session)
            true
        } catch (e: Exception) {
            clearDurably()
            false
        }
    }

    /**
     * Clears the stored session even if the caller has been cancelled, trying
     * twice. True when a clear succeeded. A clear that keeps failing is
     * reported, never swallowed silently by a cancellation (independent AI
     * review of #329, findings 1 and 4).
     */
    private suspend fun clearDurably(): Boolean = withContext(NonCancellable) {
        repeat(CLEAR_ATTEMPTS) {
            if (runCatching { store.clear() }.isSuccess) return@withContext true
        }
        false
    }

    private suspend fun signedOut(reason: SignedOutReason): AuthState {
        clearDurably()
        session.value = SessionState.SignedOut(SessionEndCause.of(reason))
        return AuthState.SignedOut(reason)
    }

    /** Reads the store and records what it holds in [sessionState]. */
    private suspend fun readStore(): StoredSessionResult = store.read().also { read ->
        session.value = when (read) {
            is StoredSessionResult.Present -> SessionState.SignedIn
            StoredSessionResult.Absent -> SessionState.SignedOut(SessionEndCause.NOT_SIGNED_IN)
            StoredSessionResult.Unrecoverable -> SessionState.SignedOut(SessionEndCause.STORED_SESSION_UNRECOVERABLE)
        }
    }

    public companion object {
        /** Refresh this long before the reported expiry: the server's clock-skew allowance. */
        public const val REFRESH_MARGIN_SECONDS: Long = 60

        private const val SERVER_ERROR = 500

        /** How many times a local clear is tried before it is reported as failed. */
        private const val CLEAR_ATTEMPTS = 2

        private val OPERATION_ID = Regex("^[0-9a-f]{32}$")

        /** 16 random bytes as 32 lowercase hex characters. */
        internal fun randomOperationId(): String =
            ByteArray(16).also { SecureRandom().nextBytes(it) }.joinToString("") { "%02x".format(it) }
    }
}
