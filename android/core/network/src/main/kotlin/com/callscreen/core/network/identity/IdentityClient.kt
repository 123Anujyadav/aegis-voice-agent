package com.callscreen.core.network.identity

import java.io.IOException
import java.io.InterruptedIOException
import java.util.concurrent.Callable
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ExecutionException
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.TimeoutException
import kotlinx.serialization.Serializable
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.Json
import okhttp3.Call
import okhttp3.Callback
import okhttp3.CertificatePinner
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okio.BufferedSink

/**
 * The identity HTTP client. Blocking: call it off the main thread.
 *
 * - **Nothing sensitive is logged.** No logging interceptor is added, and
 *   [httpClient] must not have a body-logging one: requests carry codes,
 *   proofs and refresh tokens, and responses carry tokens.
 * - **Redirects are never followed** by [defaultHttpClient], so a proof or a
 *   token goes only to [baseUrl].
 * - **Requests are never resent by OkHttp** ([defaultHttpClient]). Every
 *   proof is single-use: a resent request carries a proof the server has
 *   already seen and is refused as a replay, which would turn a lost answer
 *   (a deletion that happened, a rotation that happened) into a misleading
 *   refusal. A failed call is reported as [IdentityError.Network], and the
 *   caller retries, if it should, with a fresh proof.
 * - **[baseUrl] must be https**; plain http is accepted only for a loopback
 *   host, which only tests use.
 * - **A refused proof is tried once more after a clock correction** (F1):
 *   when identity answers ERR_INVALID_DPOP_PROOF and its `Date` header shows
 *   [proofClock] is more than [ProofClock.TOLERANCE_SECONDS] off, the clock
 *   is corrected and the request is sent again with a fresh proof, once.
 *   Identity verifies the proof before anything else on every route (no code
 *   spent, no Google token recorded, no rotation), so the retry is safe. A
 *   call bounded by a timeout (sign-out) retries only within what is left of
 *   that timeout, so the bound holds. [proofClock] must be the clock [proofs]
 *   dates proofs by.
 * - **A call given a timeout is bounded end to end** (OD-12 Android finding
 *   5): the timeout covers signing its proof, the Play Integrity token when
 *   one is due, the exchange, and the clock-correction retry, all on
 *   [elapsedMillis]. Signing and the integrity token can block (Keystore,
 *   Play services), so they run on a worker and are abandoned, and
 *   interrupted, when the time is up: nothing is then sent, and the call is
 *   [IdentityError.Network], as a call that ran out of time on the network
 *   is. A call without a timeout is unchanged.
 * - **The proof's htu** is [baseUrl] plus the route. In production that is
 *   identity's configured canonical URL (`CS_IDENTITY_ENROLLMENT_CANONICAL_URL`,
 *   `CS_IDENTITY_REFRESH_CANONICAL_URL`), which the app must be configured to
 *   match exactly. Deletion's, Google sign-in's, logout's and revoke-all's
 *   are the refresh URL's origin plus their routes.
 */
public class IdentityClient(
    baseUrl: String,
    private val proofs: DeviceProofs,
    private val integrity: IntegrityTokens = IntegrityTokens { null },
    private val httpClient: OkHttpClient = defaultHttpClient(),
    private val refreshIntegrityIntervalSeconds: Long = REFRESH_INTEGRITY_INTERVAL_SECONDS,
    private val nowSeconds: () -> Long = { System.currentTimeMillis() / 1000 },
    private val proofClock: ProofClock? = null,
    /** A monotonic clock in milliseconds, for the time a bounded call has left. */
    private val elapsedMillis: () -> Long = { System.nanoTime() / NANOS_PER_MILLI },
) {
    /**
     * When this client last asked for an integrity token (epoch seconds), or
     * null if never in this process. ADR-0031 D31.4: a token is attached at
     * enrolment, and on refresh at most once per [refreshIntegrityIntervalSeconds],
     * because Google's default quota (10,000 requests per app per day) would
     * otherwise run out at about 100 subscribers refreshing every 15 minutes.
     * A refresh without a token keeps the session's tier on the server.
     */
    @Volatile
    private var lastIntegrityAttempt: Long? = null

    private val base: HttpUrl = requireNotNull(baseUrl.trimEnd('/').toHttpUrlOrNull()) { "baseUrl is not a URL" }.also {
        require(it.isHttps || it.host in LOOPBACK) { "baseUrl must be https" }
        require(it.encodedPath == "/" && it.query == null && it.username.isEmpty()) { "baseUrl must be an origin" }
    }
    private val origin = base.toString().trimEnd('/')

    /** Requests an OTP for [msisdn] (E.164). */
    public fun requestOtp(msisdn: String): IdentityResult<OtpChallenge> {
        if (!IdentityInput.msisdn(msisdn)) return IdentityResult.Failure(IdentityError.InvalidInput)
        return call(IdentityRoutes.OTP_REQUEST, json.encodeToString(OtpRequestBody.serializer(), OtpRequestBody(msisdn)), proof = null) { status, body ->
            if (status != 202) return@call null
            val r = json.decodeFromString(OtpChallengeBody.serializer(), body)
            if (!IdentityInput.requestId(r.requestId) || r.expiresInSeconds <= 0) null else OtpChallenge(r.requestId, r.expiresInSeconds)
        }
    }

    /** Validates [code] for [requestId], enrolling this device's key. */
    public fun enrol(requestId: String, code: String): IdentityResult<IssuedTokens> {
        if (!IdentityInput.requestId(requestId) || !IdentityInput.code(code)) return IdentityResult.Failure(IdentityError.InvalidInput)
        return proofCall(IdentityRoutes.ENROLMENT, json.encodeToString(EnrolBody.serializer(), EnrolBody(requestId, code))) { status, body ->
            if (status != 200) return@proofCall null
            val r = json.decodeFromString(EnrolResponse.serializer(), body)
            tokens(r.accessToken, r.tokenType, r.expiresIn, r.refreshToken)?.takeIf { IdentityInput.sessionId(r.sessionId) }
                ?.let { IssuedTokens(it.accessToken, it.refreshToken, it.expiresInSeconds, r.sessionId) }
        }
    }

    /**
     * Rotates [refreshToken] for [sessionId], returning a new access and
     * refresh token. [operationId] (ADR-0039) is the refresh operation's id,
     * the same for every retry of one refresh: if identity rotated but the
     * answer was lost, a retry with the same id and the same [refreshToken]
     * gets new tokens instead of being treated as reuse.
     */
    public fun refresh(
        sessionId: String,
        refreshToken: String,
        operationId: String? = null,
        timeoutMillis: Long? = null,
    ): IdentityResult<IssuedTokens> {
        if (!IdentityInput.sessionId(sessionId) || !IdentityInput.refreshToken(refreshToken)) return IdentityResult.Failure(IdentityError.InvalidInput)
        if (operationId != null && !IdentityInput.refreshOperationId(operationId)) return IdentityResult.Failure(IdentityError.InvalidInput)
        val request = json.encodeToString(RefreshRequestBody.serializer(), RefreshRequestBody(sessionId, refreshToken, operationId))
        return proofCall(IdentityRoutes.REFRESH, request, timeoutMillis) { status, body ->
            if (status != 200) return@proofCall null
            val r = json.decodeFromString(RefreshResponse.serializer(), body)
            tokens(r.accessToken, r.tokenType, r.expiresIn, r.refreshToken)
        }
    }

    /**
     * Deletes the account of [sessionId]'s subscriber, on every device
     * (docs/phase19/ACCOUNT-DELETION.md). Authenticated as a refresh is: the
     * current [refreshToken] and a proof by the enrolled key. Success only on
     * the server's 204. A retry after a lost answer is answered 204 again.
     * No integrity token is sent: deletion does not use one.
     */
    public fun deleteAccount(sessionId: String, refreshToken: String): IdentityResult<Unit> {
        if (!IdentityInput.sessionId(sessionId) || !IdentityInput.refreshToken(refreshToken)) return IdentityResult.Failure(IdentityError.InvalidInput)
        return proofCall(IdentityRoutes.ACCOUNT_DELETION, json.encodeToString(RefreshBody.serializer(), RefreshBody(sessionId, refreshToken))) { status, _ ->
            if (status == 204) Unit else null
        }
    }

    /**
     * Signs in, or signs up, with a Google ID token (ADR-0035 D35.4), enrolling
     * this device's key as [enrol] does, with the same answer.
     *
     * [idToken] is the token Credential Manager returned for the nonce
     * `GoogleNonce.of(this device key's thumbprint, nonceSeed)`, and
     * [nonceSeed] that nonce's seed: the server recomputes the nonce from the
     * proof's key and the seed.
     *
     * The token is single-use, and the server records it as used BEFORE its
     * allowlist, cap, integrity and session steps, so any failure of a request
     * that may have reached the server can have used it up: [IdentityError.Network],
     * [IdentityError.SignInRefused], [IdentityError.InvalidIntegrityToken],
     * [IdentityError.TemporarilyUnavailable], [IdentityError.UnexpectedResponse]
     * and every other error. After any of them the same token must not be sent
     * again: the caller asks Google for a new one, with a new seed. The only
     * safe exceptions are [IdentityError.DeviceProofUnavailable] (nothing was
     * sent) and [IdentityError.InvalidInput] (refused by this method before
     * sending, or by the server's input check, which runs before the token is
     * recorded).
     * An integrity token is attached when one is available, as at enrolment.
     * Neither the token nor the seed is kept or logged.
     */
    public fun signInWithGoogle(idToken: String, nonceSeed: String): IdentityResult<IssuedTokens> {
        if (!IdentityInput.idToken(idToken) || !IdentityInput.nonceSeed(nonceSeed)) return IdentityResult.Failure(IdentityError.InvalidInput)
        return proofCall(IdentityRoutes.GOOGLE_SIGN_IN, json.encodeToString(GoogleSignInBody.serializer(), GoogleSignInBody(idToken, nonceSeed))) { status, body ->
            if (status != 200) return@proofCall null
            val r = json.decodeFromString(EnrolResponse.serializer(), body)
            tokens(r.accessToken, r.tokenType, r.expiresIn, r.refreshToken)?.takeIf { IdentityInput.sessionId(r.sessionId) }
                ?.let { IssuedTokens(it.accessToken, it.refreshToken, it.expiresInSeconds, r.sessionId) }
        }
    }

    /**
     * Signs out [sessionId] on the server (OD-14 option B; ADR-0035 D35.9).
     * Authenticated as a refresh is: the current [refreshToken] and a proof by
     * the enrolled key, for the logout URL. Success only on the server's 204,
     * which a retry of a session already signed out also gets (with a fresh
     * proof: never repeat one). No integrity token is sent.
     *
     * [timeoutMillis], when given, bounds this whole call: signing its proof,
     * the DNS lookup, connecting, sending and reading (see the class notes);
     * it can only shorten the client's own call timeout, never extend it. A
     * call that runs out of it is [IdentityError.Network], and is cancelled:
     * if it had not been sent yet (still signing, or still looking up the
     * host), nothing is sent afterwards.
     */
    public fun logout(sessionId: String, refreshToken: String, timeoutMillis: Long? = null): IdentityResult<Unit> =
        sessionCall(IdentityRoutes.LOGOUT, sessionId, refreshToken, timeoutMillis)

    /**
     * Signs out every session of [sessionId]'s account on the server, this one
     * included. Authenticated as [logout] is, with a proof for the revoke-all
     * URL. Success only on 204; a retry of a completed revoke-all is 204 again
     * and revokes nothing more. No integrity token is sent. [timeoutMillis] as
     * for [logout].
     */
    public fun revokeAll(sessionId: String, refreshToken: String, timeoutMillis: Long? = null): IdentityResult<Unit> =
        sessionCall(IdentityRoutes.REVOKE_ALL, sessionId, refreshToken, timeoutMillis)

    /** A sign-out request: the refresh body and a proof for [route]; success only on 204. */
    private fun sessionCall(route: String, sessionId: String, refreshToken: String, timeoutMillis: Long?): IdentityResult<Unit> {
        if (!IdentityInput.sessionId(sessionId) || !IdentityInput.refreshToken(refreshToken)) return IdentityResult.Failure(IdentityError.InvalidInput)
        return proofCall(route, json.encodeToString(RefreshBody.serializer(), RefreshBody(sessionId, refreshToken)), timeoutMillis) { status, _ ->
            if (status == 204) Unit else null
        }
    }

    /** Signing a proof: the proof, a device key that could not sign, or no time left to sign. */
    private sealed interface Signed {
        data class Proof(val value: String) : Signed
        data object Unavailable : Signed
        data object OutOfTime : Signed
    }

    /**
     * This device's proof for [route], signed before [deadline] if there is
     * one. A device key that cannot sign (a Keystore or provider failure) is
     * [Signed.Unavailable]: the request is then not sent, instead of the
     * failure escaping to the caller.
     */
    private fun sign(route: String, deadline: Long?): Signed = try {
        when (val step = withinDeadline(deadline) { proofs.proof(METHOD, origin + route) }) {
            is Step.Done -> Signed.Proof(step.value)
            Step.OutOfTime -> Signed.OutOfTime
        }
    } catch (e: Exception) {
        Signed.Unavailable
    }

    /** A step of a bounded call: done, or cut off at the call's deadline. */
    private sealed interface Step<out T> {
        data class Done<T>(val value: T) : Step<T>
        data object OutOfTime : Step<Nothing>
    }

    /**
     * [block], within what is left before [deadline] (on [elapsedMillis]).
     * It runs on [BOUNDED_STEPS] and is abandoned, and interrupted, when that
     * time is up, so a proof stuck in Keystore or an integrity request stuck
     * in Play services cannot hold a bounded call past its deadline; a result
     * that arrives later is never used. Time the clock says [block] took
     * counts too. With no deadline, [block] runs here as before. An exception
     * from [block] is rethrown.
     */
    private fun <T> withinDeadline(deadline: Long?, block: () -> T): Step<T> {
        if (deadline == null) return Step.Done(block())
        val left = deadline - elapsedMillis()
        if (left <= 0) return Step.OutOfTime
        val task = BOUNDED_STEPS.submit(Callable { block() })
        val value = try {
            task.get(left, TimeUnit.MILLISECONDS)
        } catch (e: TimeoutException) {
            task.cancel(true)
            return Step.OutOfTime
        } catch (e: InterruptedException) {
            task.cancel(true)
            Thread.currentThread().interrupt()
            return Step.OutOfTime
        } catch (e: ExecutionException) {
            throw e.cause ?: e
        }
        return if (elapsedMillis() >= deadline) Step.OutOfTime else Step.Done(value)
    }

    private fun tokens(access: String, type: String, expiresIn: Long, refresh: String): IssuedTokens? =
        if (access.isEmpty() || type != "DPoP" || expiresIn <= 0 || !IdentityInput.refreshToken(refresh)) {
            null
        } else {
            IssuedTokens(access, refresh, expiresIn, sessionId = null)
        }

    /**
     * One POST. [success] maps a non-error response, returning null for one
     * outside the contract. Problem responses map to [IdentityError]; nothing
     * from a response body ever reaches an error.
     */
    /**
     * Whether this request should carry an integrity token: always at
     * enrolment and Google sign-in (both issue a session); never on deletion,
     * logout or revoke-all (the server reads none); on refresh only if none
     * was requested for at least the
     * interval (or ever, in this process). An attempt counts whether or not a
     * token was obtained: a device that cannot get one does not ask Google
     * every 15 minutes. A clock that went backwards counts as due.
     */
    private fun integrityDue(route: String): Boolean {
        if (route == IdentityRoutes.ENROLMENT || route == IdentityRoutes.GOOGLE_SIGN_IN) return true
        if (route in NO_INTEGRITY_ROUTES) return false
        val last = lastIntegrityAttempt ?: return true
        val now = nowSeconds()
        return now < last || now - last >= refreshIntegrityIntervalSeconds
    }

    /**
     * A POST carrying this device's proof for [route], tried once more with a
     * fresh proof if identity refused the first one and its clock disagreed
     * with [proofClock] (see the class notes). A proof that cannot be signed
     * sends nothing.
     */
    private fun <T> proofCall(
        route: String,
        body: String,
        timeoutMillis: Long? = null,
        success: (Int, String) -> T?,
    ): IdentityResult<T> {
        // A bounded call has one deadline for everything it does (finding 5).
        val deadline = timeoutMillis?.let { deadlineAfter(it) }
        val proof = when (val signed = sign(route, deadline)) {
            is Signed.Proof -> signed.value
            Signed.Unavailable -> return IdentityResult.Failure(IdentityError.DeviceProofUnavailable)
            Signed.OutOfTime -> return IdentityResult.Failure(IdentityError.Network)
        }
        val (first, serverSeconds) = exchange(route, body, proof, deadline, success)
        val clock = proofClock
        if (clock == null || serverSeconds == null || first != IdentityResult.Failure(IdentityError.InvalidDeviceProof)) return first
        if (!clock.correct(serverSeconds)) return first
        // A bounded call retries only within what is left before its deadline.
        val retry = (sign(route, deadline) as? Signed.Proof)?.value ?: return first
        return exchange(route, body, retry, deadline, success).first
    }

    private fun <T> call(
        route: String,
        body: String,
        proof: String?,
        timeoutMillis: Long? = null,
        success: (Int, String) -> T?,
    ): IdentityResult<T> = exchange(route, body, proof, timeoutMillis?.let { deadlineAfter(it) }, success).first

    /** [timeoutMillis] from now on [elapsedMillis]; a huge timeout saturates rather than overflowing into the past. */
    private fun deadlineAfter(timeoutMillis: Long): Long {
        val now = elapsedMillis()
        return if (timeoutMillis > Long.MAX_VALUE - now) Long.MAX_VALUE else now + timeoutMillis
    }

    /**
     * One POST: its result, and the server's time from its `Date` header
     * (epoch seconds), if any. With a [deadline], the integrity token and the
     * exchange get only the time left before it; with none left, nothing is
     * sent and the result is [IdentityError.Network].
     */
    private fun <T> exchange(
        route: String,
        body: String,
        proof: String?,
        deadline: Long?,
        success: (Int, String) -> T?,
    ): Pair<IdentityResult<T>, Long?> {
        val integrityToken = if (proof != null && integrityDue(route)) {
            lastIntegrityAttempt = nowSeconds()
            when (val step = withinDeadline(deadline) { integrity.tokenFor(proof) }) {
                is Step.Done -> step.value?.takeIf { it.isNotEmpty() }
                Step.OutOfTime -> return IdentityResult.Failure(IdentityError.Network) to null
            }
        } else {
            null
        }
        val timeoutMillis = deadline?.let { it - elapsedMillis() }
        if (timeoutMillis != null && timeoutMillis <= 0) return IdentityResult.Failure(IdentityError.Network) to null
        val request = Request.Builder()
            .url(origin + route)
            .post(OneShotBody(body.toRequestBody(JSON)))
            .header("Accept", "application/json, application/problem+json")
            .apply {
                if (proof != null) {
                    header("DPoP", proof)
                    integrityToken?.let { header(INTEGRITY_HEADER, it) }
                }
            }
            .build()
        return try {
            val httpCall = httpClient.newCall(request)
            val response = if (timeoutMillis == null) {
                httpCall.execute()
            } else {
                capCallTimeout(httpCall, timeoutMillis)
                awaitWithin(httpCall, timeoutMillis)
            }
            response.use { handle(it, success) to it.headers.getDate("Date")?.time?.div(1000) }
        } catch (e: IOException) {
            // Includes a call that ran out of its timeout (InterruptedIOException).
            IdentityResult.Failure(IdentityError.Network) to null
        }
    }

    /**
     * Runs [httpCall] and waits at most [timeoutMillis] for its response.
     * The call's own timeout cancels it at the same moment, but cannot cut
     * short a blocking DNS lookup; waiting here rather than in execute()
     * returns to the caller on time anyway, and the cancelled call sends
     * nothing once the lookup ends. Reading the body stays bounded by the
     * call's timeout.
     */
    private fun awaitWithin(httpCall: Call, timeoutMillis: Long): Response {
        val answer = CompletableFuture<Response>()
        httpCall.enqueue(
            object : Callback {
                override fun onFailure(call: Call, e: IOException) {
                    answer.completeExceptionally(e)
                }

                override fun onResponse(call: Call, response: Response) {
                    // Too late: nobody is waiting, so close it here.
                    if (!answer.complete(response)) response.close()
                }
            },
        )
        try {
            return answer.get(timeoutMillis.coerceAtLeast(1), TimeUnit.MILLISECONDS)
        } catch (e: TimeoutException) {
            giveUp(httpCall, answer)
            throw InterruptedIOException("timeout")
        } catch (e: InterruptedException) {
            giveUp(httpCall, answer)
            Thread.currentThread().interrupt()
            throw InterruptedIOException("interrupted")
        } catch (e: ExecutionException) {
            throw e.cause as? IOException ?: IOException(e.cause)
        }
    }

    /** Cancels [httpCall]; a response that arrived meanwhile is closed. */
    private fun giveUp(httpCall: Call, answer: CompletableFuture<Response>) {
        if (!answer.cancel(false)) runCatching { answer.getNow(null)?.close() }
        httpCall.cancel()
    }

    /**
     * Bounds [httpCall] as a whole to [timeoutMillis] (at least 1 ms), or to
     * the client's own call timeout if that is shorter: never longer.
     */
    private fun capCallTimeout(httpCall: Call, timeoutMillis: Long) {
        val requested = TimeUnit.MILLISECONDS.toNanos(timeoutMillis.coerceAtLeast(1))
        val current = httpCall.timeout().timeoutNanos()
        httpCall.timeout().timeout(if (current == 0L) requested else minOf(current, requested), TimeUnit.NANOSECONDS)
    }

    private fun <T> handle(response: Response, success: (Int, String) -> T?): IdentityResult<T> {
        val text = readBounded(response) ?: return IdentityResult.Failure(IdentityError.UnexpectedResponse(response.code))
        val type = response.header("Content-Type").orEmpty().substringBefore(';').trim().lowercase()
        if (response.code >= 400) {
            if (type != "application/problem+json") return IdentityResult.Failure(IdentityError.UnexpectedResponse(response.code))
            val problem = try {
                json.decodeFromString(ProblemBody.serializer(), text)
            } catch (e: SerializationException) {
                return IdentityResult.Failure(IdentityError.UnexpectedResponse(response.code))
            } catch (e: IllegalArgumentException) {
                return IdentityResult.Failure(IdentityError.UnexpectedResponse(response.code))
            }
            val retryAfter = response.header("Retry-After")?.trim()?.toLongOrNull()?.takeIf { it >= 0 }
            return IdentityResult.Failure(IdentityError.fromProblem(problem.code, response.code, retryAfter))
        }
        // 204 has no body and no content type; only deletion, logout and revoke-all expect it.
        if (response.code == 204) return success(204, "")?.let { IdentityResult.Success(it) } ?: IdentityResult.Failure(IdentityError.UnexpectedResponse(204))
        if (type != "application/json") return IdentityResult.Failure(IdentityError.UnexpectedResponse(response.code))
        val value = try {
            success(response.code, text)
        } catch (e: SerializationException) {
            null
        } catch (e: IllegalArgumentException) {
            null
        }
        return if (value == null) IdentityResult.Failure(IdentityError.UnexpectedResponse(response.code)) else IdentityResult.Success(value)
    }

    /** The body as text, or null if it exceeds [MAX_RESPONSE_BYTES]. */
    private fun readBounded(response: Response): String? {
        val source = response.body?.source() ?: return ""
        source.request(MAX_RESPONSE_BYTES + 1)
        if (source.buffer.size > MAX_RESPONSE_BYTES) return null
        return source.buffer.readUtf8()
    }

    public companion object {
        private const val METHOD = "POST"
        private const val NANOS_PER_MILLI = 1_000_000L
        private const val INTEGRITY_HEADER = "Integrity-Token"

        /**
         * Where a bounded call's blocking steps run (signing a proof, an
         * integrity token), so they can be abandoned at its deadline. Daemon
         * threads, created as needed and reclaimed when idle.
         */
        private val BOUNDED_STEPS: ExecutorService = Executors.newCachedThreadPool { task ->
            Thread(task, "identity-bounded-step").apply { isDaemon = true }
        }

        /** Routes the server reads no integrity token on: none is requested for them. */
        private val NO_INTEGRITY_ROUTES = setOf(IdentityRoutes.ACCOUNT_DELETION, IdentityRoutes.LOGOUT, IdentityRoutes.REVOKE_ALL)

        /** ADR-0031 D31.4: on refresh, an integrity token at most once every 6 hours. */
        public const val REFRESH_INTEGRITY_INTERVAL_SECONDS: Long = 6L * 60 * 60
        private val JSON = "application/json".toMediaType()
        private val LOOPBACK = setOf("localhost", "127.0.0.1", "::1")

        /** A response is a few hundred bytes; anything far larger is refused unread. */
        internal const val MAX_RESPONSE_BYTES: Long = 16L * 1024

        private val json = Json { ignoreUnknownKeys = true }

        /**
         * A client with bounded timeouts that never follows redirects and never
         * resends a request on its own (proofs are single-use). Add no
         * body-logging interceptor to it. With [pins], a connection to that
         * host must present one of the pinned keys (ADR-0010); a mismatch is a
         * connection failure, reported as [IdentityError.Network].
         */
        public fun defaultHttpClient(pins: CertificatePins? = null): OkHttpClient = OkHttpClient.Builder()
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(15, TimeUnit.SECONDS)
            .writeTimeout(15, TimeUnit.SECONDS)
            .callTimeout(30, TimeUnit.SECONDS)
            .followRedirects(false)
            .followSslRedirects(false)
            // A proof is single-use: OkHttp must not silently resend a request with it.
            .retryOnConnectionFailure(false)
            .apply {
                if (pins != null) certificatePinner(CertificatePinner.Builder().add(pins.host, *pins.pins.toTypedArray()).build())
            }
            .build()
    }
}

@Serializable
private data class OtpRequestBody(val msisdn: String)

@Serializable
private data class OtpChallengeBody(val requestId: String, val expiresInSeconds: Long)

@Serializable
private data class EnrolBody(val requestId: String, val code: String)

@Serializable
private data class RefreshBody(val sessionId: String, val refreshToken: String)

/** The refresh body (ADR-0039): [operationId] is omitted when null. */
@Serializable
private data class RefreshRequestBody(val sessionId: String, val refreshToken: String, val operationId: String? = null)

@Serializable
private data class GoogleSignInBody(val idToken: String, val nonceSeed: String)

@Serializable
private data class EnrolResponse(
    val accessToken: String,
    val tokenType: String,
    val expiresIn: Long,
    val refreshToken: String,
    val sessionId: String,
)

@Serializable
private data class RefreshResponse(
    val accessToken: String,
    val tokenType: String,
    val expiresIn: Long,
    val refreshToken: String,
)

@Serializable
private data class ProblemBody(val code: String? = null)

/**
 * A request body OkHttp must never send twice (independent AI review of #329,
 * finding 2). retryOnConnectionFailure(false) does not stop OkHttp's
 * RetryAndFollowUpInterceptor from resending the identical request on a 503
 * with "Retry-After: 0", or on a 421: it would re-send the same DPoP proof,
 * refresh token, Google ID token or OTP. A one-shot body makes OkHttp return
 * that response instead; every retry this client makes signs a fresh proof.
 */
private class OneShotBody(private val delegate: RequestBody) : RequestBody() {
    override fun contentType(): MediaType? = delegate.contentType()

    override fun contentLength(): Long = delegate.contentLength()

    override fun isOneShot(): Boolean = true

    override fun writeTo(sink: BufferedSink): Unit = delegate.writeTo(sink)
}
