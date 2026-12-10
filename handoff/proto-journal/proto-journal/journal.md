---
id: proto-journal/journal
kind: result
tags:
    - proto-journal
    - stretch
    - measured
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**Stretch: journal on engine disk, measured.** `LLM.__journal(handle:)` writes JSONL (`/var/lib/dagger/proto-journal/<handle>.jsonl`) and fsyncs each append. Keep a pruneable owner edge on the last reopened checkpoint, replace it at each append. `Query.__llmFromJournal(handle:)` reads all lines, prefers the last live anchor, otherwise reconstructs from the last checkpoint + all message deltas. No active client need hold an ID or a checkpoint. Single writer only; not a crash-safe store. Does not persist mailboxes.

`journal.sh`, N=600, one append per step, no receiver in session B until A is gone. seq0 wrote 3 messages and 155348 B (includes the recording embedded in the model name); at step 300 appended 2 messages/670 B; at step 600 appended 3 messages/849 B. File: **556477 B**. Earlier run without config inheritance: 93176852 B; repeating the recording every line dominated the journal. After A closed: no session edges, 3020 engine results including exactly **one LLM**, anchor closure 6. Open solely by journal key: **20 ms** (anchor hit), 1202-message projection hash equal, file `step 600`, spawn and tool continuation returned `602\n600\ncontinued`. Appending that continuation wrote 10 messages in 1954 B, file 558431 B.

After B closed, `journal_after.sh`: C1 opened the last journal entry, read `continued` + `step 600`. C1 closed. Prune with no session holding the anchor: **6 engine results**, C2 failed `load Workspace ref: … missing shared result`. Disk text survived; current state did not. `engineLab.restart` creates fresh storage here: no same-volume restart durability test. A real journal needs an independent owner of its state objects and/or a recoverable content representation; an on-disk list of engine handles alone isn't one.
