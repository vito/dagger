package core

// PROTOTYPE (proto-journal): an append-only per-agent journal of
// checkpoints on engine disk, so a conversation survives the session that
// wrote it with no client holding anything. Not product code.
//
// One file per agent handle, <dir>/<handle>.jsonl, one JSON line per entry:
//
//	{"seq":N, "base":K, "messages":[...], "state":{checkpoint minus messages}, "anchor":"<handle ID>"}
//
// An entry's history is the previous entry's first K messages followed by
// its own: an entry normally carries only the messages appended since the
// last one (K = previous length); a history that was rewritten (compaction,
// rewind) is written whole (K = 0). The state part is small and written
// whole each time. "anchor" is the opened conversation, kept alive by an
// owner edge of its own (dagql.Cache.ProtoAnchor) until the next entry
// replaces it: that edge is what keeps the referenced state results alive
// once no session holds them.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
)

type llmJournalEntry struct {
	Seq      int            `json:"seq"`
	Base     int            `json:"base"`
	Messages []*LLMMessage  `json:"messages"`
	State    *LLMCheckpoint `json:"state"`
	// InheritConfig: the model/provider/effort/owner fields are the previous
	// entry's (left empty in State). A model name can be large (a recording).
	InheritConfig bool   `json:"inheritConfig,omitempty"`
	Anchor        string `json:"anchor,omitempty"`
}

func sameJournalConfig(a, b *LLMCheckpoint) bool {
	return a.Model == b.Model && a.Provider == b.Provider && a.ReasoningEffort == b.ReasoningEffort &&
		a.OwnerAgentHandle == b.OwnerAgentHandle && a.DisableDefaultSystemPrompt == b.DisableDefaultSystemPrompt &&
		a.MaxSteps == b.MaxSteps
}

var journalHandleRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func llmJournalPath(handle string) (string, error) {
	if !journalHandleRE.MatchString(handle) {
		return "", fmt.Errorf("invalid journal handle %q", handle)
	}
	dir := os.Getenv("_DAGGER_PROTO_JOURNAL_DIR")
	if dir == "" {
		dir = "/var/lib/dagger/proto-journal"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, handle+".jsonl"), nil
}

// readLLMJournal replays a journal file: the last entry's checkpoint with its
// full message history, and that entry's anchor.
func readLLMJournal(path string) (*LLMCheckpoint, *llmJournalEntry, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<30)
	var msgs []*LLMMessage
	var last *llmJournalEntry
	n := 0
	for sc.Scan() {
		var e llmJournalEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, nil, 0, fmt.Errorf("journal line %d: %w", n+1, err)
		}
		if e.Base > len(msgs) {
			return nil, nil, 0, fmt.Errorf("journal line %d: base %d beyond %d messages", n+1, e.Base, len(msgs))
		}
		msgs = append(msgs[:e.Base:e.Base], e.Messages...)
		if e.InheritConfig && last != nil && e.State != nil {
			st := *e.State
			st.Model, st.Provider, st.ReasoningEffort = last.State.Model, last.State.Provider, last.State.ReasoningEffort
			st.OwnerAgentHandle = last.State.OwnerAgentHandle
			st.DisableDefaultSystemPrompt, st.MaxSteps = last.State.DisableDefaultSystemPrompt, last.State.MaxSteps
			e.State = &st
		}
		last = &e
		n++
	}
	if err := sc.Err(); err != nil {
		return nil, nil, 0, err
	}
	if last == nil {
		return nil, nil, 0, fmt.Errorf("journal %s is empty", path)
	}
	cp := *last.State
	cp.Messages = msgs
	return &cp, last, n, nil
}

// AppendLLMJournal checkpoints llm, opens the checkpoint as a fresh
// conversation (sel opens it as a dagql result), anchors that result, appends
// the entry to the agent's journal and drops the previous entry's anchor.
func AppendLLMJournal(
	ctx context.Context,
	srv *dagql.Server,
	llm *LLM,
	handle string,
	rematerialize bool,
	open func(ctx context.Context, cp *LLMCheckpoint) (dagql.AnyResult, error),
) (*LLMJournalReport, error) {
	path, err := llmJournalPath(handle)
	if err != nil {
		return nil, err
	}
	cp, err := llm.Checkpoint(ctx, srv, rematerialize)
	if err != nil {
		return nil, err
	}
	opened, err := open(ctx, cp)
	if err != nil {
		return nil, fmt.Errorf("open checkpoint: %w", err)
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return nil, err
	}
	if err := cache.ProtoAnchor(ctx, opened); err != nil {
		return nil, err
	}
	anchorID, err := opened.ID()
	if err != nil {
		return nil, err
	}
	anchor, err := anchorID.Encode()
	if err != nil {
		return nil, err
	}

	entry := llmJournalEntry{Anchor: anchor}
	var prevAnchor string
	prev, last, n, err := readLLMJournal(path)
	switch {
	case err == nil:
		entry.Seq = n
		prevAnchor = last.Anchor
		if len(prev.Messages) <= len(cp.Messages) && reflect.DeepEqual(
			jsonRoundTrip(prev.Messages), jsonRoundTrip(cp.Messages[:len(prev.Messages)])) {
			entry.Base = len(prev.Messages)
		}
	case os.IsNotExist(err):
	default:
		return nil, err
	}
	entry.Messages = cp.Messages[entry.Base:]
	state := *cp
	state.Messages = nil
	if prev != nil && sameJournalConfig(prev, cp) {
		entry.InheritConfig = true
		state.Model, state.Provider, state.ReasoningEffort, state.OwnerAgentHandle = "", "", "", ""
	}
	entry.State = &state
	line, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if prevAnchor != "" && prevAnchor != anchor {
		var id call.ID
		if err := id.Decode(prevAnchor); err == nil {
			if err := cache.ProtoUnanchor(ctx, id.EngineResultID()); err != nil {
				return nil, fmt.Errorf("drop previous anchor: %w", err)
			}
		}
	}
	report := &LLMJournalReport{
		Anchor: anchor, Seq: entry.Seq, Base: entry.Base,
		MessagesWritten: len(entry.Messages), LineBytes: len(line) + 1,
	}
	if st, err := os.Stat(path); err == nil {
		report.FileBytes = st.Size()
	}
	return report, nil
}

// LLMJournalReport describes one appended journal entry.
type LLMJournalReport struct {
	Anchor          string `json:"anchor"`
	Seq             int    `json:"seq"`
	Base            int    `json:"base"`
	MessagesWritten int    `json:"messagesWritten"`
	LineBytes       int    `json:"lineBytes"`
	FileBytes       int64  `json:"fileBytes"`
}

// ReadLLMJournal replays the agent's journal: its last checkpoint (full
// history) and the anchor that entry left.
func ReadLLMJournal(handle string) (*LLMCheckpoint, string, error) {
	path, err := llmJournalPath(handle)
	if err != nil {
		return nil, "", err
	}
	cp, last, _, err := readLLMJournal(path)
	if err != nil {
		return nil, "", err
	}
	return cp, last.Anchor, nil
}

func jsonRoundTrip(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}
