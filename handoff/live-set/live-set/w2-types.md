---
id: live-set/w2-types
kind: result
tags:
    - live-set
    - measurement
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

End W2 session, counts by type (complete). X = Xp + Xf per type; S = L1 + X. L2 = L1 with 605 LLMs replaced by 1 (604 fewer), everything else identical. No LLM predecessor is counted unless reachable from a current state root.

| Type | L1 | L2cut | Xp | Xf |
|---|---:|---:|---:|---:|
|Directory|205|3|1402|1001|
|Function|22|4|813|25|
|Container|2|1|806|0|
|Changeset|200|1|200|400|
|FunctionArg|8|4|613|1|
|LLM|605|1|0|0|
|TypeDef|26|9|370|30|
|ObjectTypeDef|22|6|356|38|
|String|0|0|201|201|
|EnumTypeDef|0|0|209|4|
|File|1|0|2|200|
|Workspace|201|1|0|0|
|EnumValueTypeDef|0|0|145|0|
|ListTypeDef|1|1|49|9|
|InputTypeDef|0|0|27|0|
|FieldTypeDef|0|0|22|0|
|InterfaceTypeDef|0|0|9|0|
|ScalarTypeDef|0|0|8|0|
|Module|3|2|1|3|
|Boolean|0|0|3|0|
|ModuleSource|2|1|0|1|
|CacheVolume|0|0|2|0|
|unknown|0|0|0|1|
|ClientFilesyncMirror|0|0|1|0|
|GoCli, Host, SourceMap (each)|1|1|0|0|

Xp fields include one-time `Query.__functionExact` 813 and `Query.__functionArgExact` 613, `Directory.withoutDirectory` 601, `Container.directory`, `Container.withExec`, `Directory.withChanges` 400 each. Xf includes `Container.rootfs` 401, `Directory.changes` and `Directory.directory` 400 each, `Changeset.asPatch`, `Container.stdout`, `Host.directory` 200 each. The latter are per-step work, not repeated schema construction.
