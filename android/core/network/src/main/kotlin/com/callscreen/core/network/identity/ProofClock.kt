package com.callscreen.core.network.identity

import kotlin.math.abs

/**
 * The clock DPoP proofs are dated by: the device clock, corrected by what
 * identity's own responses say the time is (F1; the owner's decision of
 * 2026-11-20 to address clock skew safely).
 *
 * Identity accepts a proof only with `iat` within its freshness window (2
 * minutes old to 60 seconds ahead). A phone whose clock is further off has
 * every proof refused, refresh, sign-in and sign-out alike. When identity
 * refuses a proof, [IdentityClient] reads the response's `Date` header and,
 * if it shows this clock is more than [TOLERANCE_SECONDS] off, [correct] sets
 * the offset and the request is tried once more with a fresh proof.
 *
 * Bounded and narrow: only a refusal from identity (over the client's TLS,
 * certificate-pinned in production) can change it; an offset beyond
 * [MAX_CORRECTION_SECONDS] is ignored; it lives in memory only and starts at
 * zero in every process. It dates proofs; it authorises nothing.
 */
public class ProofClock(
    private val deviceSeconds: () -> Long = { System.currentTimeMillis() / MILLIS_PER_SECOND },
) {
    @Volatile
    private var offset: Long = 0

    /** The correction applied to the device clock, in seconds. */
    public val offsetSeconds: Long get() = offset

    /** Now, for a proof's `iat`: the device clock plus the correction. */
    public fun nowSeconds(): Long = deviceSeconds() + offset

    /**
     * Learns that identity's time is [serverEpochSeconds]. Returns true when
     * this clock was more than [TOLERANCE_SECONDS] off and has been corrected
     * (a retry with a fresh proof may now pass); false when it was already
     * close enough, or the difference is implausibly large and is ignored.
     */
    public fun correct(serverEpochSeconds: Long): Boolean {
        val device = deviceSeconds()
        val skew = serverEpochSeconds - device
        if (abs(skew) > MAX_CORRECTION_SECONDS) return false
        if (abs(serverEpochSeconds - (device + offset)) <= TOLERANCE_SECONDS) return false
        offset = skew
        return true
    }

    /** The correction's bounds. */
    public companion object {
        private const val MILLIS_PER_SECOND = 1000L

        /**
         * A difference this small is left alone: well inside identity's
         * window, and larger than the Date header's one-second resolution plus
         * any reasonable network delay.
         */
        public const val TOLERANCE_SECONDS: Long = 30

        /** Beyond a week the answer is not trusted as a clock correction. */
        public const val MAX_CORRECTION_SECONDS: Long = 7L * 24 * 60 * 60
    }
}
