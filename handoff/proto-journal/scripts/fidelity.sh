#!/bin/sh
# Compare the complete JSON message/config payload, not just displayed text.
# Run with `dagger run sh /src/handoff/proto-journal/scripts/fidelity.sh`.
set -eu
. "$(dirname "$0")/lib.sh"
d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
q='{llm(model:"claude-sonnet-4-5", provider:"anthropic") {withoutDefaultSystemPrompt {withReasoningEffort(effort:"low") {withSystemPrompt(prompt:"Be brief.") {withPrompt(prompt:"inspect",origin:{kind:AGENT, agentName:"peer",ref:"#2",replyTo:"#1"}) {withResponse(inputTokens:11,outputTokens:7,cachedTokenReads:3,cachedTokenWrites:5,totalTokens:26,content:[{kind:THINKING,text:"reason",signature:"opaque-signature"},{kind:TOOL_CALL,callId:"t",toolName:"example",arguments:"{\"n\":1}"}]) {withToolResult(callId:"t",content:"result",errored:false,blocks:[{kind:TEXT,text:"attached"}]) {id}}}}}}}}'
gq "$q" >"$d/orig"
l=$(jq -er '..|objects|.id? // empty' "$d/orig")
gq "{node(id:\"$l\") { ... on LLM { transcript __checkpoint } } }" >"$d/before"
jq -e '{cp:.data.node.__checkpoint|strings} | select(.cp!=null)' "$d/before" >"$d/vars"
gqf 'query($cp:String!){__llmFromCheckpoint(checkpoint:$cp) { transcript __checkpoint }}' "$d/vars" >"$d/after"
jq -eS '.data.node | select(.transcript!=null) | {transcript,checkpoint:(.__checkpoint|fromjson)}' "$d/before" >"$d/a"
jq -eS '.data.__llmFromCheckpoint | select(.transcript!=null) | {transcript,checkpoint:(.__checkpoint|fromjson)}' "$d/after" >"$d/b"
cmp "$d/a" "$d/b"
jq -c '{same:true, messages:(.checkpoint.messages|length), model:.checkpoint.model, effort:.checkpoint.reasoningEffort, refs:[.checkpoint.messages[].origin.ref|strings], usage:[.checkpoint.messages[].token_usage.total_tokens|select(.>0)]}' "$d/a"
