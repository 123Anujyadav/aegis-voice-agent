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
