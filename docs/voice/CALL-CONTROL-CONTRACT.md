# The call-control contract (VA-6)

- **Status:** DEFINED for local implementation, 2026-11-21 (owner authorisation VA-6 §6.4).
  - The Go port, `voicesession.CallLeg`, is the contract the orchestrator depends on.
  - The conformance test (`packages/go/voicesession/callcontract_test.go`) is its executable form.
  - The only implementation is a **test-only fake carrier** (`fakecarrier_test.go`). It has no network code and can make no telephone call.
- **No real adapter is authorised:** the carrier and CPaaS choice, P1-38 and X4 are all blocked.
- **The wire form (§4) is a draft.** It is not in `contracts/proto`, whose generated code is drift-checked in CI. It moves there when an adapter is authorised and the hosting ADR is decided.

## 1. The port

```go
type CallLeg interface {
    Answered() <-chan struct{}   // closed once, when the caller is connected and media can flow
    HungUp() <-chan struct{}     // closed once, when the caller or the carrier ends the leg
    Frames() <-chan media.Frame  // the caller's audio; closed when the leg's media ends
    Output() voice.FrameSink     // the agent's audio
    Release() error              // this side hangs up; idempotent
}
```

## 2. Guarantees an adapter must give

| # | Guarantee | Why the orchestrator depends on it |
|---|---|---|
| C1 | `Answered` closes **at most once**, and only when media can flow both ways | R1 and the announcement start on it |
| C2 | `HungUp` closes **at most once**. It may close before `Answered` (a caller who gives up while it rings) | The session ends with `call_ended`; before answer, nothing starts |
| C3 | **No caller frame before `Answered`**, and none after the leg's media ends | The pipeline must not hear audio from a call that is not connected |
| C4 | `Frames` is **closed** when the media ends: on `HungUp`, or on `Release` | The session's frame pump exits on it |
| C5 | Frames are **20 ms** of the pipeline's format (PCM16 mono 16 kHz unless configured otherwise), with sequence numbers strictly increasing | The pipeline's format is fixed per session; audio intelligence works per frame |
| C6 | The adapter **never blocks** delivering caller audio. If the session is behind, it drops and counts | A stalled consumer must not back up into the carrier |
| C7 | `Output().Deliver(ctx, f)` **honours `ctx`** (returns at once if it is done); returns `voice.ErrBackpressure` when behind; and **refuses every frame once the leg has ended** | The stale-audio guard depends on `ctx`; no audio may reach a caller after the call ended |
| C8 | `Release` is **idempotent**. It ends the media both ways (C4, C7). It need not close `HungUp`, since this side hung up | The session calls it exactly once at the end, but it must be safe to repeat |
| C9 | **Hang-up ordering:** when the far end hangs up, the adapter closes `HungUp` **before** it fails `Deliver` for that reason | Best-effort only: the hang-up and the failed delivery reach the session by different paths. So the session also checks: a failed or timed-out turn on a leg whose `HungUp` is closed is treated as the hang-up, never as a fault (`actor.go`, `legGone`) |
| C10 | **No recording.** The adapter never writes audio to disk or any store (I9, INV-VO-1) and never logs audio or words | Nothing records (`ANNOUNCEMENT-DECISION.md` §1); ANN-R is barred |

## 3. What the orchestrator promises in return

- It reads `Frames` continuously until the channel closes or the call ends.
- It calls `Release` once at the end, after asking the pipeline to stop. The pipeline's stop does not wait for its goroutines, so a frame in flight may still be offered after `Release`; C7 (refuse after the end, honour `ctx`) is what keeps it from the caller.
- It never delivers audio before `Answered`.
- It treats `HungUp` as the end of the call, at any point.

## 4. Draft wire form (for the future adapter between the telephony plane and `session-orchestrator`)

```proto
// DRAFT. Not in contracts/proto; not generated; not used.
syntax = "proto3";
package callscreen.callcontrol.v1;

service CallControl {
  // One stream per call, opened by the telephony plane when a call is offered.
  rpc Session(stream CarrierEvent) returns (stream OrchestratorEvent);
}

message CarrierEvent {
  string call_id = 1;                 // opaque; never the caller's number
  oneof event {
    Answered answered = 2;
    AudioFrame audio = 3;
    HungUp hung_up = 4;
  }
}
message OrchestratorEvent {
  string call_id = 1;
  oneof event {
    AudioFrame audio = 2;             // the agent's speech
    Release release = 3;
  }
}
message Answered {}
message HungUp { string cause = 1; }  // a declared code, never free text
message Release { string reason = 1; }
message AudioFrame {
  uint64 sequence = 1;
  bytes pcm16 = 2;                    // 20 ms, 16 kHz mono; never persisted (I9)
}
```

**Open with the hosting ADR:**
- which plane opens the stream (`telephony-gateway` or `media-relay`; the documents conflict);
- mTLS and workload identity on it;
- how back-pressure maps onto the stream (C6, C7).
