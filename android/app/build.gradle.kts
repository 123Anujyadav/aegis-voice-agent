// =============================================================================
// :app — the application shell.
//
// Thin by design. It owns the dependency-injection graph root, the navigation
// host and the merged manifest, and nothing else. Any business logic appearing
// here is a boundary violation (Phase 1 §3): it belongs in a feature module,
// which can be tested without building the whole application.
//
// Build variants, signing and packaging come from the convention plugin; this
// file declares only this module's dependencies.
// =============================================================================

plugins {
    id("callscreen.android.application")
    id("callscreen.android.compose")
    id("callscreen.android.hilt")
}

android {
    namespace = "com.callscreen"

    defaultConfig {
        // Instrumented tests run under HiltTestApplication (app/src/androidTest),
        // so a test can replace a module with a fixture; production is unchanged.
        testInstrumentationRunner = "com.callscreen.app.HiltTestRunner"

        // identity's public origin (configuration, NOT a secret). Device proofs
        // sign <origin>/v1/otp/validate and <origin>/v1/token/refresh, which
        // must equal identity's CS_IDENTITY_ENROLLMENT_CANONICAL_URL and
        // CS_IDENTITY_REFRESH_CANONICAL_URL exactly. Unset (the default), the
        // build has no identity server and sign-in reports itself unavailable;
        // no host is assumed. Set it with -Pcallscreen.identityBaseUrl=https://...
        val identityBaseUrl = providers.gradleProperty("callscreen.identityBaseUrl").getOrElse("")
        require(Regex("^[A-Za-z0-9:/._-]*$").matches(identityBaseUrl)) { "callscreen.identityBaseUrl must be a plain URL" }
        buildConfigField("String", "IDENTITY_BASE_URL", "\"$identityBaseUrl\"")

        // edge-api's public origin (configuration, NOT a secret). It must equal
        // edge-api's CS_EDGE_API_PUBLIC_ORIGIN, which every proof's htu is
        // checked against. Unset (the default) means protected requests are
        // unavailable; no host is assumed. -Pcallscreen.edgeApiBaseUrl=https://...
        val edgeApiBaseUrl = providers.gradleProperty("callscreen.edgeApiBaseUrl").getOrElse("")
        require(Regex("^[A-Za-z0-9:/._-]*$").matches(edgeApiBaseUrl)) { "callscreen.edgeApiBaseUrl must be a plain URL" }
        buildConfigField("String", "EDGE_API_BASE_URL", "\"$edgeApiBaseUrl\"")

        // The Google Cloud project number linked to this app in Play Console
        // (an identifier, NOT a secret), for Play Integrity standard requests
        // (ADR-0031). Unset (the default) means no integrity tokens are sent
        // and identity records sessions as unverified.
        // -Pcallscreen.playIntegrityCloudProjectNumber=<digits>
        val playIntegrityProject = providers.gradleProperty("callscreen.playIntegrityCloudProjectNumber").getOrElse("")
        require(Regex("^[0-9]*$").matches(playIntegrityProject)) { "callscreen.playIntegrityCloudProjectNumber must be digits" }
        buildConfigField("String", "PLAY_INTEGRITY_CLOUD_PROJECT_NUMBER", "\"$playIntegrityProject\"")

        // Google sign-in's server (web) OAuth client id (ADR-0035, ADR-0036):
        // an identifier, NOT a secret, and the same value as identity's
        // CS_IDENTITY_GOOGLE_SERVER_CLIENT_ID (the ID token's audience). No
        // client secret exists anywhere. Unset (the default) means this build
        // has no Google sign-in: Credential Manager is never asked.
        // -Pcallscreen.googleServerClientId=<digits>-<id>.apps.googleusercontent.com
        val googleServerClientId = providers.gradleProperty("callscreen.googleServerClientId").getOrElse("")
        require(Regex("^[A-Za-z0-9._-]*$").matches(googleServerClientId)) { "callscreen.googleServerClientId must be a plain client id" }
        buildConfigField("String", "GOOGLE_SERVER_CLIENT_ID", "\"$googleServerClientId\"")

        // Certificate pins for each origin (ADR-0010: "our own leaf and a
        // backup pin"). These are configuration, NOT secrets: hashes of public
        // keys, as sha256/<base64>, at least two each, comma-separated. Unset
        // (the default) means no pinning, which is today's behaviour. A value
        // that is set but unusable turns that endpoint off rather than leaving
        // it unpinned. They must be set before a release (readiness §7).
        // -Pcallscreen.identityCertPins=sha256/...,sha256/...
        val identityCertPins = providers.gradleProperty("callscreen.identityCertPins").getOrElse("")
        require(Regex("^[A-Za-z0-9+/=,]*$").matches(identityCertPins)) { "callscreen.identityCertPins must be sha256/<base64> pins, comma-separated" }
        buildConfigField("String", "IDENTITY_CERT_PINS", "\"$identityCertPins\"")
        val edgeApiCertPins = providers.gradleProperty("callscreen.edgeApiCertPins").getOrElse("")
        require(Regex("^[A-Za-z0-9+/=,]*$").matches(edgeApiCertPins)) { "callscreen.edgeApiCertPins must be sha256/<base64> pins, comma-separated" }
        buildConfigField("String", "EDGE_API_CERT_PINS", "\"$edgeApiCertPins\"")
    }
}

dependencies {
    // Core modules the shell genuinely needs to start the application. It
    // deliberately does NOT depend on every core module: the shell should not
    // be a convenience aggregator, because that makes every module a
    // transitive dependency of every other and defeats incremental builds.
    implementation(projects.core.common)
    implementation(projects.core.designsystem)
    implementation(projects.core.ui)
    implementation(projects.core.shared)
    implementation(projects.core.logging)
    // The identity flow: orchestration, its HTTP client and session store
    // (api from core:auth), and the device-key proofs.
    implementation(projects.core.auth)
    implementation(projects.core.security)
    // The on-device pre-filter (ADR-0002 Stage 1): the call screening service,
    // declared in core:telephony's manifest, and the caller list it reads.
    implementation(projects.core.telephony)

    implementation(projects.feature.onboarding)
    implementation(projects.feature.calls)
    implementation(projects.feature.screening)
    implementation(projects.feature.summary)
    implementation(projects.feature.protection)
    implementation(projects.feature.assistant)
    implementation(projects.feature.family)
    implementation(projects.feature.settings)
    implementation(projects.feature.business)


    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.navigation.compose)
    implementation(libs.androidx.lifecycle.runtime.ktx)
    implementation(libs.hilt.navigation.compose)
    implementation(libs.timber)
    // Google sign-in (ADR-0035, ADR-0036): Credential Manager, its Play
    // services provider (Android 13 and earlier) and Google's ID option.
    implementation(libs.androidx.credentials)
    implementation(libs.androidx.credentials.play.services.auth)
    implementation(libs.googleid)

    // Instrumented tests: the system role and permission dialogs live in another app.
    androidTestImplementation(libs.androidx.test.uiautomator)
    // The on-device session test runs the real IdentityClient against a local HTTPS fake of identity.
    androidTestImplementation(libs.okhttp.mockwebserver)
    androidTestImplementation(libs.okhttp.tls)
    // Screens rendered on the JVM with Robolectric (provided by callscreen.android.compose).
    testImplementation(libs.androidx.compose.ui.test.junit4)
    testImplementation(libs.junit4)
    // The session wiring test runs the real IdentityClient against a local fake of identity.
    testImplementation(libs.okhttp.mockwebserver)
}

// HardCodedTextGuardTest and TranslationConsistencyTest read every module's main sources and
// resources, which Gradle does not otherwise count as this module's test
// inputs: without this, a change elsewhere left a stale pass up to date locally.
tasks.withType<Test>().configureEach {
    inputs.files(
        fileTree(rootDir) {
            include("**/src/main/**")
            exclude("**/build/**", ".gradle/**", "build-logic/**")
        },
    ).withPathSensitivity(PathSensitivity.RELATIVE).withPropertyName("everyModulesMainSources")
}
