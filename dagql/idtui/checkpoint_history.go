package idtui

import (
	"crypto/rand"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/dagger/dagger/dagql/dagui"
)

// CheckpointTranscript is one public message block in a restored agent's
// committed history. It is a local presentation row, not archived telemetry.
type CheckpointTranscript struct {
	Agent, Name, Role, Text                               string
	OriginKind, OriginAgentName, OriginRef, OriginReplyTo string
}

// ShowCheckpointHistory supplies read-only conversation rows to the same DB
// and log renderer as the live conversation. There are no replayable call
// IDs or original timings at this cut. Do not publish these as fresh spans:
// the messages (possibly from earlier resumes) have not been sent again.
func (fe *frontendPretty) ShowCheckpointHistory(messages []CheckpointTranscript) {
	fe.dispatch(func() { fe.showCheckpointHistory(messages) })
}

func (fe *frontendPretty) showCheckpointHistory(messages []CheckpointTranscript) {
	rows := make([]dagui.SpanSnapshot, 0, len(messages))
	root := fe.db.PrimarySpan
	// A separate, presentation-only trace keeps live-log reconnects from
	// replacing these terminals with an empty read from the live engine.
	var traceID dagui.TraceID
	rand.Read(traceID.TraceID[:])
	texts := make(map[dagui.SpanID]string, len(messages))
	if fe.traceLogProviders == nil {
		fe.traceLogProviders = make(map[dagui.TraceID]func(dagui.SpanID, bool))
	}
	fe.traceLogProviders[traceID] = func(id dagui.SpanID, _ bool) {
		if text, ok := texts[id]; ok && fe.logs.Logs[id] == nil {
			_, _ = fe.logs.spanLogs(id).WriteMarkdown([]byte(text))
		}
	}
	fe.logCache.init()
	fe.logCache.releases[traceID] = func(LogRelease) {} // no live subscription to release
	now := time.Now()
	for i, m := range messages {
		var id dagui.SpanID
		rand.Read(id.SpanID[:])
		at := now.Add(time.Duration(i)) // stable order, not source timestamps
		role := m.Role
		if role == "tool" {
			role = "assistant" // the text explicitly labels this as a tool result
		}
		snapshot := dagui.SpanSnapshot{
			ID: id, ParentID: root, TraceID: traceID, StartTime: at, EndTime: at,
			Name: "Checkpoint: " + ansi.Strip(m.Name), AgentOwner: m.Agent,
			Message: "received", LLMRole: role, Final: true, HasLogs: true,
			LLMOriginKind: m.OriginKind, LLMOriginAgentName: ansi.Strip(m.OriginAgentName), LLMOriginRef: ansi.Strip(m.OriginRef), LLMOriginReplyTo: ansi.Strip(m.OriginReplyTo),
		}
		rows = append(rows, snapshot)
		texts[id] = ansi.Strip(m.Text) + "\n"
	}
	fe.db.ImportSnapshots(rows)
	fe.checkpointConversation = map[string][]*dagui.MessageNode{}
	for _, row := range rows {
		if span := fe.db.Spans.Map[row.ID]; span != nil {
			fe.checkpointConversation[row.AgentOwner] = append(fe.checkpointConversation[row.AgentOwner], &dagui.MessageNode{Span: span})
		}
	}
	fe.viewDirty = true
	fe.Update()
}
