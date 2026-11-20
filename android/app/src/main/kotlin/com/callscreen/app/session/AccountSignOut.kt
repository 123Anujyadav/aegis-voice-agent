package com.callscreen.app.session

import com.callscreen.core.auth.IdentityAuthenticator
import com.callscreen.core.auth.RevokeAllOutcome
import com.callscreen.core.auth.SignOutOutcome
import com.callscreen.feature.settings.SignOutService
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.withContext

/**
 * Settings' sign-out over the app's one authenticator, found by
 * [authenticator] on [io] (building the identity flow stays off the main
 * thread, as for SessionSignals). With no authenticator (no identity server
 * in this build) there is nothing to sign out of.
 *
 * A sign-out the person confirmed runs in [scope], which outlives the screen
 * (A4 review M1): leaving Settings, or the app being closed from Recents,
 * mid-way through the up-to-20-second retries must not abandon it, or the
 * phone could stay signed in (owner decision Q2: signing out always signs
 * this phone out) or be signed out without the notice. The caller still
 * waits for the outcome while it is there.
 */
internal class AccountSignOut(
    private val scope: CoroutineScope,
    private val io: CoroutineDispatcher = Dispatchers.IO,
    private val authenticator: () -> IdentityAuthenticator?,
) : SignOutService {

    private suspend fun auth(): IdentityAuthenticator? = withContext(io) { authenticator() }

    override suspend fun isSignedIn(): Boolean = auth()?.isSignedIn() ?: false

    override suspend fun signOut(): SignOutOutcome =
        scope.outliving { auth()?.signOut() ?: SignOutOutcome.NotSignedIn }

    override suspend fun signOutEverywhere(): RevokeAllOutcome =
        scope.outliving { auth()?.signOutEverywhere() ?: RevokeAllOutcome.NotSignedIn }
}

/**
 * Runs [block] in this scope and waits for it. If the waiting caller is
 * cancelled, [block] carries on to its end in this scope.
 */
internal suspend fun <T> CoroutineScope.outliving(block: suspend () -> T): T = async { block() }.await()
