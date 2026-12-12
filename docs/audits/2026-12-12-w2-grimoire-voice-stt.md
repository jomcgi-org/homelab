# Where live speech would enter Grimoire

Grimoire has a destination for a finished utterance. Its campaign API accepts text, timestamps, source, confidence and audience. The caller must supply the transcription. The source tree establishes neither a streaming decoder nor a measured latency for live speech. [UtteranceRequest][request] and [text-only contract test][validation]

```mermaid
flowchart LR
  C[Caller] -->|submits finished text| I[ingest_utterance]
  I -->|locks and checks| S[Session and consent rows]
  I -->|appends accepted utterance| E[Session event]
```

The session lock orders writes against pauses. Consent locks cover the subsequent append and commit. A capture client would need to stop listening separately when consent changes. [ingest_utterance][ingest]

## High priority: segment speech before submitting text

Keep a short rolling buffer of audio frames per input. Use voice activity detection (VAD) to open a segment on speech. Include buffered audio to preserve the first consonant. Close after sustained silence or a maximum duration. Flush on normal stream closure and discard pending audio on consent loss. Timestamp boundaries from sample offsets. Freeze the final text before submission. The API validates timestamp order and limits text to 4,000 characters. It has no partial-result update field. [UtteranceRequest][request]

Longer silence thresholds join clauses across pauses and delay every final result. Short thresholds split hesitant speakers and increase requests. A duration cap bounds memory during continuous speech. A split inside a word can corrupt both adjacent transcripts.

Replay labeled fixtures with quiet onsets, mid-sentence pauses, continuous speech and an abrupt disconnect. Sweep the silence threshold with the same decoder. Count clipped words, false splits and lost final segments. Record the median and 95th percentile from last spoken sample to visible text. Time endpoint detection, queue wait, decoding, commit and display separately.

## High priority: preserve who may speak for whom

For separate browser microphones, retain caller attribution. For a mixed table microphone, use session-local speaker labels. Diarization groups similar speech across turns. It supplies no proof that a cluster belongs to a campaign member. Keep uncertain and overlapping turns unattributed to individuals. Individual microphones simplify attribution but require a device per participant. Table labels accept a shared device at the cost of ambiguity and broader consent.

The browser path binds the speaker to the caller. Adapter sources require a DM. A named member must belong to the campaign. A table label without a member requires active consent from every current campaign member. Discord requires a member. The request has one confidence value, with no separate score for speaker identity. [ingest_utterance][ingest] and [UtteranceRequest][request]

Replay two labeled voices with interruptions. Score missed speech, false speech and speaker confusion separately against hand-marked intervals. Revoke one member's consent during a mixed turn. Verify that the adapter discards the audio and the API rejects a late submission. Exercise the existing browser impersonation and table consent cases. [Attribution tests][attribution]

## High priority: recover a final result without duplicating it

Allocate one request UUID per final segment. Retain its immutable payload until acknowledgement within a bounded retry window. A lost response after commit can otherwise duplicate a turn. With the same session, author and request UUID, append_event derives the same event ID. It checks body and audience before returning the existing row. Ingest still checks session state and consent first. [append_event][append] and [ingest_utterance][ingest]

Retry transient delivery failures with backoff. Stop on revoked consent, a closed session or a conflicting payload. An in-memory retry buffer loses pending turns on process restart. Durable buffering improves recovery but creates another copy subject to deletion. Start with bounded memory and surface dropped turns to the caller. The existing redaction job scrubs stored utterances and removes derived vectors. Its scope would exclude an adapter spool. [redact_transcripts][redact]

Drop the first acknowledgement after commit. Replay the identical request and count one event. Change its text and expect a conflict. Repeat after a pause and confirm that the retry cannot append. Restart the adapter mid-turn and check the displayed gap. [Retry contract][retry]

## Medium priority: size a separate CPU decoder before reserving a GPU

The campaign Application specifies one API replica. Its chart requests 50m CPU and 256Mi of memory and limits memory to 1Gi. The redaction worker requests 100m CPU and has a 256Mi memory limit. These values describe existing workloads. They provide no decoder benchmark or GPU capacity measurement. [Application override][app], [API resources][api] and [redaction worker][worker]

Give a prototype decoder its own process and resource budget. Bound its queue by audio duration. Measure decoded audio seconds per wall second at one stream, then increase simultaneous streams until queue age grows. Compare offered speech seconds per second with sustained throughput. Include model memory, per-stream buffers and peak resident memory during startup. Separate scheduling protects API requests from decoder contention and adds a network hop.

Run the same model, precision and fixtures on CPU and an available GPU. Report cold-start time, warm throughput, word error rate and final-text latency at each concurrency. Record CPU throttling, peak host memory and peak device memory. Test under bursts as well as continuous speech. GPU batching can improve throughput while waiting for a batch increases latency at low load. Reserve a device only if the CPU misses the chosen delay budget and the GPU meets it under the same load.

## Low priority: tune batching after measuring recovery under load

Kill the prototype decoder with a full queue. Report expired segments, recovery time and the oldest queued segment after restart. Compare immediate dispatch with a bounded batch wait. Keep the smallest batch that sustains the offered load within the delay budget. Larger batches concentrate more unfinished work in one failure. Use synthetic audio and publish aggregate timings. The repository provides no measured basis for choosing a batch size today.

[request]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/router.py#L3054-L3071
[validation]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/transcripts_test.py#L595-L615
[ingest]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/router.py#L3373-L3489
[attribution]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/transcripts_test.py#L378-L499
[append]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/session_events.py#L47-L95
[redact]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/jobs.py#L76-L175
[retry]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/transcripts_test.py#L565-L591
[app]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/campaign/deploy/application.yaml#L38-L48
[api]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/campaign/chart/values.yaml#L161-L166
[worker]: https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/campaign/chart/values.yaml#L207-L214
