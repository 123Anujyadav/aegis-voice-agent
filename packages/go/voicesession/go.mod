// =============================================================================
// packages/go/voicesession — the voice session orchestrator (VA-5b).
//
// One actor per call: it owns the conversation engine, is the only writer of
// engine events, drives the voice pipeline's lifecycle, and holds the call's
// bounded, in-memory context. Design:
// docs/voice/VA-5-SESSION-ORCHESTRATOR-DESIGN.md.
//
// WHY A SEPARATE MODULE. It joins voice and conversation, and a composition
// root (voiceintel) already imports voice, so it cannot live in voice. It is a
// leaf: imported by nothing yet. No telephony is integrated; a CallLeg port is
// the boundary, faked in tests.
//
// DEPENDENCIES: voice, conversation, runtime, media, and what those pull in;
// providerconformance for tests only (its standard-library realprovider gate,
// VA-10.2, and diskguard check, VA-10.6). No HTTP, no provider SDK, no model runtime, no database, no
// third-party module.
// =============================================================================

module github.com/callscreen/callscreen-platform/packages/go/voicesession

go 1.25.0

require (
	github.com/callscreen/callscreen-platform/packages/go/audiointel v0.0.0
	github.com/callscreen/callscreen-platform/packages/go/conversation v0.0.0
	github.com/callscreen/callscreen-platform/packages/go/governance v0.0.0
	github.com/callscreen/callscreen-platform/packages/go/media v0.0.0
	github.com/callscreen/callscreen-platform/packages/go/metrics v0.0.0
	github.com/callscreen/callscreen-platform/packages/go/providerconformance v0.0.0
	github.com/callscreen/callscreen-platform/packages/go/runtime v0.0.0
	github.com/callscreen/callscreen-platform/packages/go/speech v0.0.0
	github.com/callscreen/callscreen-platform/packages/go/voice v0.0.0
)

require github.com/callscreen/callscreen-platform/packages/go/audiobridge v0.0.0 // indirect

replace github.com/callscreen/callscreen-platform/packages/go/audiobridge => ../audiobridge

replace github.com/callscreen/callscreen-platform/packages/go/audiointel => ../audiointel

replace github.com/callscreen/callscreen-platform/packages/go/conversation => ../conversation

replace github.com/callscreen/callscreen-platform/packages/go/governance => ../governance

replace github.com/callscreen/callscreen-platform/packages/go/media => ../media

replace github.com/callscreen/callscreen-platform/packages/go/metrics => ../metrics

replace github.com/callscreen/callscreen-platform/packages/go/runtime => ../runtime

replace github.com/callscreen/callscreen-platform/packages/go/speech => ../speech

replace github.com/callscreen/callscreen-platform/packages/go/voice => ../voice

replace github.com/callscreen/callscreen-platform/packages/go/providerconformance => ../providerconformance

replace github.com/callscreen/callscreen-platform/packages/go/telephony => ../telephony
