package com.callscreen.core.network.identity

import java.util.concurrent.TimeUnit
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest

/**
 * The next request, waiting at most [seconds]. MockWebServer.takeRequest()
 * without a timeout waits forever, so a request that never arrives would hang
 * the whole test task until Gradle's 10-minute limit with nothing to show;
 * this fails at once, saying how many requests did arrive, with a thread dump.
 */
internal fun MockWebServer.takeWithin(seconds: Long = 10): RecordedRequest =
    takeRequest(seconds, TimeUnit.SECONDS) ?: throw AssertionError(
        "no request reached the mock server within $seconds s (requests so far: $requestCount)\n" + threadDump(),
    )

private fun threadDump(): String = Thread.getAllStackTraces().entries.joinToString("\n") { (thread, frames) ->
    "\"${thread.name}\" ${thread.state}\n" + frames.take(25).joinToString("\n") { "    at $it" }
}

/**
 * The fake server's origin by its IPv4 address. MockWebServer.url() names it
 * "localhost", which on GitHub's Linux runners also resolves to ::1. After a
 * new connection fails (as the offline tests make it), OkHttp avoids that
 * route for new connections, so the next attempt went to [::1], where the
 * server (bound to 127.0.0.1) is not listening, and never arrived (PR #329).
 */
internal fun MockWebServer.ipv4Origin(): String = url("/").newBuilder().host("127.0.0.1").build().toString()
