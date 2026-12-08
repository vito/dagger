---
id: proto-thin-client/engine-retention-cause
kind: result
tags:
    - proto-thin-client
    - m3
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

The full snapshot read is not a cheap observation. In a fresh engine running one 200-step thin turn (tag t5), the CLI showed 402 messages after 83 fetches. `/debug/dagql/egraph` counted 135,719 results: 19,294 LLMMessage, 38,442 LLMContentBlock and 19,221 each of JSON, LLMContentBlockKind and LLMMessageRole. Engine HeapAlloc sampled around a GC request was 353,157,472 bytes. These counts support the diagnosis that reading the entire message list from successive snapshot receivers materializes older messages repeatedly. Telemetry suppression doesn't suppress these GraphQL results. Actual stack-by-stack attribution of retained bytes was not measured.

Recommendation: keep the handle-based controls and filtered roster, but return transcript **deltas** keyed by a stable step/message cursor, ideally outside the dagql result graph, with a reset marker on reseed and span IDs for tool calls. Returning fewer rows to the CLI alone is not enough: count engine result nodes and bytes in the next A/B. No delta reader was built or measured.
