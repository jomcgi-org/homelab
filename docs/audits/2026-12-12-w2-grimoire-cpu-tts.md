# Grimoire NPC speech on a local CPU

Benchmark a CPU renderer before adding persistent audio. Grimoire currently sends text and voice hints to the browser. The audited playback path supplies no server inference time, audio sample or listening score. Each source link pins the audited revision of main.

```mermaid
flowchart LR
    Feed[Viewer's event feed] --> Reader[createEventReader]
    Reader --> Queue[createSpeaker]
    Map[Campaign voice presets] --> Queue
    Device[Installed voices] --> Queue
    Queue --> Speech[Browser speech synthesis]
```

[ReadAloud wiring](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/web/friends/src/voices/ReadAloud.tsx#L50-L81) and [createSpeaker](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/web/friends/src/lib/read-aloud.js#L158-L219).

## High priority | Measure delay and intelligibility together

A listener waits for the next eligible event and any speech ahead of it. The queue orders a delivery by sequence. New narration cancels older deliveries. Browser voice selection happens just before playback. A CPU renderer would add worker wait, model startup, synthesis and audio transfer. Faster inference alone could still leave a listener waiting behind another request. [createEventReader](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/web/friends/src/lib/read-aloud.js#L114-L154) and [createSpeaker.deliver](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/web/friends/src/lib/read-aloud.js#L188-L235).

Run an isolated comparison using the same short NPC replies, invented names and paragraph of narration for each voice. Record CPU model, core limit, thread count, model revision and output format. Time the first request after process start and repeated requests with a loaded model. Disable the audio cache for both. Repeat with one listener and simultaneous distinct requests. Record queue wait, synthesis time divided by audio duration, and elapsed time from selection to first audible sample. Report sample counts and median and 95th percentile delays separately. A ratio below one means the worker generated audio faster than playback. It gives no bound on startup delay.

Compare whole-clip delivery with playback after the first complete sentence. Sentence delivery can start earlier but can break phrasing or introduce gaps. Randomize paired recordings against browser output at matched volume. Have listeners transcribe names and rate pacing and speaker distinctness without seeing the engine. Publish errors and timing by passage length before selecting a model or worker count.

## High priority | Preserve speaker identity across renderers

The API canonicalizes NPC UUIDs and checks campaign membership. Labels keep their spelling. Players receive a campaign-specific reference for an NPC. A DM sees its key. Both views carry the same rate, pitch and hint. Browser presets fall back to the narrator and then neutral settings. Voice resolution tries ordered name substrings, exact locale, base language and device default. Two devices can therefore agree on the NPC and select different voices. [validate_speaker_key and voice_view](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/voices.py#L52-L102), [upsert_voice](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/voices.py#L153-L168) and [voicePreset and resolveVoice](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/web/friends/src/lib/read-aloud.js#L3-L31).

Resolve an explicit model revision and voice ID on the server from the campaign preset. Keep browser hints for local playback. This adds a mapping to maintain when models change. It also lets repeat requests select the same voice despite different installed browser voices. Specify how unsupported pitch or rate maps to renderer settings before comparing output. Test two campaigns with the same NPC UUID, a free label and a missing preset. Verify equivalent DM and player events resolve the same settings within each campaign. Verify the player response keeps the opaque key. The existing reference tests cover case normalization and campaign separation. [speaker_ref assertions](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/voices_test.py#L379-L384).

## Medium priority | Cache repeated authorized renders in Garage

Grimoire already separates Garage clients for image claims. Its image derivative lookup hashes the source key and includes the preset in the path. A miss reads and renders the source. A failed write still returns the rendered bytes. This provides a storage pattern for audio. Today's speaker constructs an utterance directly from text. [Image storage clients](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/images.py#L92-L135), [derivative](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/api/grimoire/images.py#L205-L235) and [createSpeaker](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/web/friends/src/lib/read-aloud.js#L195-L219).

Start with table narration. Authorize the viewer against the current event before every lookup, including hits. Derive text on the server from that authorized event. Use a private campaign prefix and hash a structured encoding of the exact text, model revision, voice ID, effective controls and codec version. This makes preset edits miss automatically. Old objects consume space until expiry. A hash gives a stable key but grants no access.

Compare the saved CPU time on repeat playback with Garage read time and stored bytes. If most lines play once, writes add latency and storage for little return. Test two concurrent misses and count renders. Consider coalescing identical work only if duplicates matter. Test a second authorized read with synthesis disabled, then edit the preset and expect a miss. Retract the event and verify denial even with warm audio. Inject a write failure and verify the caller still receives the clip.

A trial needs a private bucket claim, scoped service access and an expiry policy before its first write. Removing playback code can leave audio behind. Verify expiry or purge the trial prefix after rollback. The existing image claims document retained objects and keys. [Garage claim lifecycle](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/deploy/README.md#L41-L53).

## Low priority | Add a server playback path behind the existing reader

Keep audience selection ahead of either renderer. The reader skips initial history, sorts new events and excludes private replies from the DM speaker. A reveal can contain several selected items. The speaker already tracks a generation so late callbacks after Stop cannot advance a new queue. Settings changes stop playback. A device without speech synthesis currently hides the control. [createEventReader](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/web/friends/src/lib/read-aloud.js#L114-L155), [createSpeaker.stop and advance](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/web/friends/src/lib/read-aloud.js#L175-L219) and [ReadAloud](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/grimoire/web/friends/src/voices/ReadAloud.tsx#L65-L88).

Give each selected item one playback owner. On timeout before audio starts, cancel the fetch and speak the item locally if browser speech is available. Discard late audio using the generation and item identity. After playback starts, skip a failed clip rather than repeating its opening. This trades a possible missing ending for protection against double speech. With neither renderer available, leave the text readable. Keep private replies and reveals on the existing path during a table-only trial.

Inject a delayed response, then press Stop or deliver newer narration. Verify the old response stays silent. Force a pre-playback failure and count exactly one browser utterance. Simulate an error after playback starts and count zero fallback utterances. Repeat without browser speech support and with a private player event on a DM device.
