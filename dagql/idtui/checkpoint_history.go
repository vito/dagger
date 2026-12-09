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
	Agent, Name, Role, Text string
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
	var traceID dagui.TraceID
	if primary := fe.db.Spans.Map[root]; primary != nil {
		traceID = primary.TraceID
	}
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
		}
		rows = append(rows, snapshot)
		_, _ = fe.logs.spanLogs(id).WriteMarkdown([]byte(ansi.Strip(m.Text) + "\n"))
	}
	fe.db.ImportSnapshots(rows)
	fe.viewDirty = true
	fe.Update()
}
