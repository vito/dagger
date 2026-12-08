package daggercmd

// PROTOTYPE (not for merge): `DAGGER_AGENT_THIN=1 dagger agent`, a client that
// does not ingest the session's telemetry. It is still the session's main
// client -- it serves the attachables (host files, secrets and LLM
// credentials, prompts) exactly as `dagger agent` does -- but its engine
// session (Params.TelemetryThin) only negotiates the trace subscription,
// subscribes to no metrics, and receives agent control records alone on the
// log push (GET /v1/logs?display=control). The focused agent's conversation
// is read from `llm.agent(handle:, name:).snapshot.messages`, addressed by
// handle only, whenever a control record says it stepped; prompts go through
// `agent.send` + `agent.resume`. The roster is projected from the control
// records. Rendering is a deliberately plain command view in the pretty
// frontend (so the TUI console can drive it), or plain stdout/stdin without
// one.

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	telemetry "github.com/dagger/otel-go"
	"github.com/spf13/cobra"
	"github.com/vito/tuist"
	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"

	"dagger.io/dagger"
	"github.com/dagger/dagger/dagql/idtui"
	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/agentcontrol"
	"github.com/dagger/dagger/engine/client"
	"github.com/dagger/dagger/internal/cmd/dagger/llmconfig"
)

// protoProcessStart approximates when the process started, for the
// prompt-ready marks (M2 of the prototype's measurements).
var protoProcessStart = time.Now()

// thinAgentMode reports whether DAGGER_AGENT_THIN selects the thin client.
// Nested clients (commands run inside a session) are never thin.
func thinAgentMode() bool {
	return (os.Getenv("DAGGER_AGENT_THIN") != "" || protoThinFlag) && !client.NestedSession()
}

// protoThinFlag and protoModelFlag are hidden `dagger agent` flags standing
// in for DAGGER_AGENT_THIN and DAGGER_AGENT_MODEL where env can't be set.
var (
	protoThinFlag  bool
	protoModelFlag string
	protoDeltaFlag bool
)

func init() {
	agentCmd.Flags().BoolVar(&protoDeltaFlag, "proto-delta", false, "Use cursor pages instead of full lists in thin mode")
	_ = agentCmd.Flags().MarkHidden("proto-delta")
	agentCmd.Flags().BoolVar(&protoThinFlag, "proto-thin", false, "PROTOTYPE: thin client (DAGGER_AGENT_THIN)")
	agentCmd.Flags().StringVar(&protoModelFlag, "proto-model", "", "PROTOTYPE: the spawned agent's model (DAGGER_AGENT_MODEL)")
	_ = agentCmd.Flags().MarkHidden("proto-thin")
	_ = agentCmd.Flags().MarkHidden("proto-model")
}

// protoAgentModel is the model DAGGER_AGENT_MODEL or --proto-model picks.
// "proto-steps:<steps>:<convs>:<tag>" builds a recording/ model in place:
// <convs> conversations, each answering the prompt "run <tag>-<i>" with
// <steps> DangEval tool calls (each a distinct withNewFile/file/contents
// chain) and a final "done" -- the memory-evidence agent workload's shape,
// without an argv-sized recording.
func protoAgentModel() string {
	model := protoModelFlag
	if model == "" {
		model = os.Getenv("DAGGER_AGENT_MODEL")
	}
	if spec, ok := strings.CutPrefix(model, "proto-steps:"); ok {
		parts := strings.SplitN(spec, ":", 3)
		if len(parts) == 3 {
			steps, err1 := strconv.Atoi(parts[0])
			convs, err2 := strconv.Atoi(parts[1])
			if err1 == nil && err2 == nil {
				return protoRecording(steps, convs, parts[2])
			}
		}
	}
	return model
}

func protoRecording(steps, convs int, tag string) string {
	type block struct {
		Kind      string `json:"kind"`
		Text      string `json:"text,omitempty"`
		CallID    string `json:"callId,omitempty"`
		ToolName  string `json:"toolName,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	}
	type message struct {
		Role    string  `json:"role"`
		Content []block `json:"content"`
	}
	var msgs []message
	for c := 1; c <= convs; c++ {
		t := fmt.Sprintf("%s-%d", tag, c)
		msgs = append(msgs, message{Role: "USER", Content: []block{{Kind: "TEXT", Text: "run " + t}}})
		for i := range steps {
			callID := fmt.Sprintf("c%d-%d", c, i)
			args, _ := json.Marshal(map[string]string{
				"source": fmt.Sprintf(`[directory.withNewFile("f.txt", "%s-%d-0").file("f.txt").contents]`, t, i),
			})
			msgs = append(msgs,
				message{Role: "ASSISTANT", Content: []block{{Kind: "TOOL_CALL", CallID: callID, ToolName: "DangEval", Arguments: string(args)}}},
				message{Role: "USER", Content: []block{{Kind: "TOOL_RESULT", CallID: callID, Text: "x"}}},
			)
		}
		msgs = append(msgs, message{Role: "ASSISTANT", Content: []block{{Kind: "TEXT", Text: "done"}}})
	}
	data, _ := json.Marshal(msgs)
	return "recording/" + base64.StdEncoding.EncodeToString(data)
}

// markPromptReady records, as an internal span named with the offset, how
// long after process start the prompt became usable, in either mode. With
// DAGGER_PROTO_READY_FILE set it is appended there too.
func markPromptReady(ctx context.Context, mode string) {
	ms := time.Since(protoProcessStart).Milliseconds()
	_, span := Tracer().Start(ctx, fmt.Sprintf("proto: %s prompt ready +%dms", mode, ms), telemetry.Internal())
	span.SetAttributes(attribute.Int64("dagger.io/proto.ready_ms", ms), attribute.String("dagger.io/proto.mode", mode))
	span.End()
	if path := os.Getenv("DAGGER_PROTO_READY_FILE"); path != "" {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintf(f, "%s ready_ms=%d\n", mode, ms)
			f.Close()
		}
	}
}

// thinEngineParams turns finalized engine params into the thin client's.
func thinEngineParams(params client.Params) client.Params {
	params.TelemetryThin = true
	params.EngineLogs = thinControlSink{}
	params.EngineMetrics = nil
	if params.EngineLogsWithoutCloud != nil {
		params.EngineLogsWithoutCloud = thinControlSink{}
	}
	params.EngineMetricsWithoutCloud = nil
	return params
}

// thinControl routes decoded control records to the running thin client.
var thinControl struct {
	mu sync.Mutex
	fn func(agentcontrol.Agent)
}

func setThinControlListener(fn func(agentcontrol.Agent)) {
	thinControl.mu.Lock()
	thinControl.fn = fn
	thinControl.mu.Unlock()
}

// thinControlSink is the thin session's EngineLogs: it keeps agent control
// records and drops everything else (an engine that predates
// display=control sends everything; it is dropped here too).
type thinControlSink struct{}

var _ sdklog.Exporter = thinControlSink{}

func (thinControlSink) Export(_ context.Context, recs []sdklog.Record) error {
	thinControl.mu.Lock()
	fn := thinControl.fn
	thinControl.mu.Unlock()
	for _, rec := range recs {
		if !agentcontrol.IsRecord(rec) {
			continue
		}
		a, _, err := agentcontrol.Decode(rec)
		if err != nil || a == nil || fn == nil {
			continue
		}
		fn(*a)
	}
	return nil
}

func (thinControlSink) Shutdown(context.Context) error   { return nil }
func (thinControlSink) ForceFlush(context.Context) error { return nil }

// runThinAgent is `dagger agent` in thin mode: compose and spawn the agent
// as the normal path does, then hand the prompt to the thin client.
func runThinAgent(cmd *cobra.Command, args []string) error {
	if err := llmconfig.RefreshOAuthTokensIfNeeded(cmd.Context()); err != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), "failed to refresh LLM OAuth tokens:", err)
	}
	params, err := artifactClientParams(client.Params{SkipWorkspaceModules: true}, args)
	if err != nil {
		return err
	}
	return withReconnectableEngine(cmd.Context(), params, false, func(ctx context.Context, eng *commandEngine) error {
		engineClient := eng.Client()
		dag := engineClient.Dagger()
		ready, err := ensureAgentLLMConfigured(ctx, "",
			canPromptForInit(progress, stdinIsTTY, false),
			engineClient.LLMConfigured,
			func(ctx context.Context) (bool, error) {
				return llmconfig.InteractiveSetup(ctx, Frontend)
			},
			(&shellCallHandler{}).reloadLLMConfig,
		)
		if err != nil || !ready {
			return err
		}
		agent, err := composeAgents(ctx, dag, args, cmd)
		if err != nil {
			return err
		}
		handle, err := agent.Handle(ctx)
		if err != nil {
			return err
		}
		c := newThinController(dag, handle, defaultAgentName)
		return c.run(ctx, cmd.InOrStdin(), cmd.OutOrStdout())
	})
}

// thinAgent is one roster entry, as the control records describe it.
type thinAgent struct {
	handle, name, parent string
	state                string
	digest               string
	revision             int64
	seq                  int
}

// thinMessage is one message of a snapshot, as the API returns it.
type thinMessage struct {
	Role   string `json:"role"`
	Origin *struct {
		Kind      string `json:"kind"`
		AgentName string `json:"agentName"`
		Ref       string `json:"ref"`
	} `json:"origin"`
	Content []struct {
		Kind      string `json:"kind"`
		Text      string `json:"text"`
		ToolName  string `json:"toolName"`
		Arguments string `json:"arguments"`
		Errored   bool   `json:"errored"`
	} `json:"content"`
}

type thinSnapshot struct {
	Tail     string `json:"tail"`
	State    string `json:"state"`
	Error    string `json:"error"`
	Snapshot struct {
		Messages   []thinMessage `json:"messages"`
		TokenUsage struct {
			InputTokens  int64 `json:"inputTokens"`
			OutputTokens int64 `json:"outputTokens"`
			TotalTokens  int64 `json:"totalTokens"`
		} `json:"tokenUsage"`
	} `json:"snapshot"`
}

// Pure lookups and snapshot reads, with telemetry suppressed so polling a
// long conversation does not grow the session's telemetry.
const thinSnapshotQuery = `query ThinSnapshot($handle: String!, $name: String!) {
  llm {
    agent(handle: $handle, name: $name) {
      state
      error
      snapshot {
        messages {
          role
          origin { kind agentName ref }
          content { kind text toolName arguments errored }
        }
        tokenUsage { inputTokens outputTokens totalTokens }
      }
    }
  }
}`

const thinDeltaQuery = `query ThinDelta($handle: String!, $name: String!, $epoch: Int!, $after: Int!) {
  llm { agent(handle: $handle, name: $name) {
    state error tail: __protoTail(epoch: $epoch, after: $after)
    snapshot { tokenUsage { inputTokens outputTokens totalTokens } }
  } }
}`

const thinStateQuery = `query ThinState($handle: String!, $name: String!) {
  llm { agent(handle: $handle, name: $name) { state } }
}`

const thinSendQuery = `query ThinSend($handle: String!, $name: String!, $message: String!) {
  llm { agent(handle: $handle, name: $name) { send(message: $message) } }
}`

const thinResumeQuery = `query ThinResume($handle: String!, $name: String!) {
  llm { agent(handle: $handle, name: $name) { resume } }
}`

const thinInterruptQuery = `query ThinInterrupt($handle: String!, $name: String!) {
  llm { agent(handle: $handle, name: $name) { pause(interrupt: true) } }
}`

// thinController owns the roster, the focus and the polling; the view only
// renders what it is handed.
type thinController struct {
	dag  *dagger.Client
	root string

	mu      sync.Mutex
	agents  map[string]*thinAgent
	focus   string
	seq     int
	fetches int
	// fetched is the message count last rendered for the focus.
	fetched  int
	epoch    int
	focusGen int

	wake chan struct{}
	quit context.CancelFunc

	ui  *thinUI
	out io.Writer
}

func newThinController(dag *dagger.Client, handle, name string) *thinController {
	c := &thinController{
		dag:    dag,
		root:   handle,
		agents: map[string]*thinAgent{},
		focus:  handle,
		wake:   make(chan struct{}, 1),
	}
	c.agents[handle] = &thinAgent{handle: handle, name: name, state: "IDLE", seq: c.nextSeq()}
	return c
}

func (c *thinController) nextSeq() int {
	c.seq++
	return c.seq
}

func (c *thinController) poke() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// onControl folds one control record into the roster, and wakes the poller
// when the focused agent committed a step or changed state.
func (c *thinController) onControl(rec agentcontrol.Agent) {
	c.mu.Lock()
	a := c.agents[rec.Handle]
	if a == nil {
		a = &thinAgent{handle: rec.Handle, seq: c.nextSeq()}
		c.agents[rec.Handle] = a
	}
	if rec.Revision < a.revision {
		c.mu.Unlock()
		return
	}
	changed := a.digest != rec.Digest || a.state != rec.State
	a.revision = rec.Revision
	a.name, a.parent, a.state, a.digest = rec.Name, rec.Parent, rec.State, rec.Digest
	focused := rec.Handle == c.focus
	c.mu.Unlock()
	c.pushRoster()
	if focused && changed {
		c.poke()
	}
}

func (c *thinController) roster() ([]*thinAgent, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := make([]*thinAgent, 0, len(c.agents))
	for _, a := range c.agents {
		cp := *a
		list = append(list, &cp)
	}
	slices.SortFunc(list, func(a, b *thinAgent) int { return a.seq - b.seq })
	return list, c.focus
}

func (c *thinController) focused() *thinAgent {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := *c.agents[c.focus]
	return &cp
}

func (c *thinController) pushRoster() {
	list, focus := c.roster()
	var parts []string
	for i, a := range list {
		label := fmt.Sprintf("%d:%s %s", i+1, a.name, strings.ToLower(a.state))
		if a.handle == focus {
			label = "[" + label + "]"
		}
		parts = append(parts, label)
	}
	line := "agents " + strings.Join(parts, "  ")
	if c.ui != nil {
		c.ui.update(func(v *thinView) { v.roster = line })
	} else if c.out != nil {
		fmt.Fprintln(c.out, "#", line)
	}
}

func (c *thinController) do(ctx context.Context, query, op string, vars map[string]any, data any) error {
	return c.dag.Do(ctx, &dagger.Request{Query: query, OpName: op, Variables: vars}, &dagger.Response{Data: data})
}

func (c *thinController) vars(a *thinAgent) map[string]any {
	return map[string]any{"handle": a.handle, "name": a.name}
}

// fetch reads the focused agent's conversation and renders what is new; a
// focus change renders it whole.
func (c *thinController) fetch(ctx context.Context) error {
	a := c.focused()
	var res struct {
		LLM struct {
			Agent thinSnapshot `json:"agent"`
		} `json:"llm"`
	}
	c.mu.Lock()
	epoch, after, gen := c.epoch, c.fetched, c.focusGen
	c.mu.Unlock()
	query, op, vars := thinSnapshotQuery, "ThinSnapshot", c.vars(a)
	if protoDeltaFlag {
		query, op = thinDeltaQuery, "ThinDelta"
		vars["epoch"], vars["after"] = epoch, after
	}
	start := time.Now()
	err := c.do(engine.ContextWithTelemetrySuppression(ctx), query, op, vars, &res)
	took := time.Since(start)
	if err != nil {
		return err
	}
	snap := res.LLM.Agent
	msgs := snap.Snapshot.Messages
	startIndex, n := 0, len(msgs)
	if protoDeltaFlag {
		var page struct {
			Epoch, Start, Total int
			Messages            []thinMessage
		}
		if err := json.Unmarshal([]byte(snap.Tail), &page); err != nil {
			return err
		}
		if page.Epoch != epoch && page.Start != 0 || page.Start != 0 && page.Start != after || page.Start+len(page.Messages) > page.Total {
			return fmt.Errorf("inconsistent transcript cursor: %d:%d", page.Epoch, page.Start)
		}
		msgs, epoch, startIndex = page.Messages, page.Epoch, page.Start
		n = startIndex + len(msgs)
		if n < page.Total {
			c.poke()
		}
	}
	c.mu.Lock()
	if c.focus != a.handle || c.focusGen != gen {
		c.mu.Unlock()
		return nil
	}
	c.fetches++
	fetches := c.fetches
	from := c.fetched
	if protoDeltaFlag {
		from = startIndex
	} else {
		if from > n {
			from = 0
		}
		msgs = msgs[from:]
	}
	c.fetched, c.epoch = n, epoch
	if cur := c.agents[a.handle]; cur != nil && snap.State != "" {
		cur.state = snap.State
	}
	c.mu.Unlock()

	var lines []string
	for _, m := range msgs {
		lines = append(lines, thinMessageLines(m)...)
	}
	status := fmt.Sprintf("%s (%s) %s · %d messages · tokens in %d out %d · fetch #%d %s",
		a.name, shortHandle(a.handle), strings.ToLower(snap.State), n,
		snap.Snapshot.TokenUsage.InputTokens, snap.Snapshot.TokenUsage.OutputTokens, fetches, took.Round(time.Millisecond))
	if snap.Error != "" {
		status += " · error: " + firstLine(snap.Error)
	}
	reset := from == 0
	if c.ui != nil {
		c.ui.update(func(v *thinView) {
			if reset {
				v.lines = nil
			}
			v.lines = append(v.lines, lines...)
			v.status = status
		})
	} else if c.out != nil {
		for _, l := range lines {
			fmt.Fprintln(c.out, l)
		}
	}
	c.pushRoster()
	return nil
}

func shortHandle(h string) string {
	if len(h) > 10 {
		return h[:10]
	}
	return h
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// thinMessageLines renders one message as plain logical lines.
func thinMessageLines(m thinMessage) []string {
	var lines []string
	prefix := "› "
	switch m.Role {
	case "ASSISTANT":
		prefix = "● "
	case "SYSTEM":
		n := 0
		for _, b := range m.Content {
			n += len(b.Text)
		}
		return []string{fmt.Sprintf("  [system prompt, %d chars]", n)}
	}
	if m.Origin != nil && m.Origin.Kind != "" && m.Origin.Kind != "USER" {
		from := m.Origin.AgentName
		if from == "" {
			from = strings.ToLower(m.Origin.Kind)
		}
		prefix = fmt.Sprintf("⇠ %s %s: ", from, m.Origin.Ref)
	}
	for _, b := range m.Content {
		switch b.Kind {
		case "TEXT":
			for i, l := range strings.Split(strings.TrimRight(b.Text, "\n"), "\n") {
				if i == 0 {
					lines = append(lines, prefix+l)
				} else {
					lines = append(lines, "  "+l)
				}
			}
		case "THINKING":
			lines = append(lines, "  (thinking) "+clip(b.Text, 100))
		case "TOOL_CALL":
			lines = append(lines, "  ⚒ "+b.ToolName+" "+clip(b.Arguments, 160))
		case "TOOL_RESULT":
			mark := "↳"
			if b.Errored {
				mark = "✗"
			}
			lines = append(lines, fmt.Sprintf("    %s %s (%d bytes)", mark, clip(b.Text, 140), len(b.Text)))
		default:
			lines = append(lines, "  ["+strings.ToLower(b.Kind)+"]")
		}
	}
	return lines
}

// command runs one line of input: a slash command, or a prompt for the
// focused agent.
func (c *thinController) command(ctx context.Context, line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	notice := func(s string) {
		if c.ui != nil {
			c.ui.update(func(v *thinView) { v.notice = s })
		} else if c.out != nil {
			fmt.Fprintln(c.out, "#", s)
		}
	}
	switch {
	case line == "/quit" || line == "/exit":
		c.quit()
		return
	case strings.HasPrefix(line, "/focus"):
		arg := strings.TrimSpace(strings.TrimPrefix(line, "/focus"))
		if err := c.setFocus(arg); err != nil {
			notice(err.Error())
			return
		}
		notice("focused " + arg)
		c.poke()
		return
	case line == "/verify-tail" && c.ui != nil:
		// Once, AFTER the heap and result-count samples: compare the actual
		// accumulated render with a fresh render of the original full query.
		var full struct{ LLM struct{ Agent thinSnapshot } }
		if err := c.do(engine.ContextWithTelemetrySuppression(ctx), thinSnapshotQuery, "ThinSnapshot", c.vars(c.focused()), &full); err != nil {
			notice(err.Error())
			return
		}
		var want []string
		for _, msg := range full.LLM.Agent.Snapshot.Messages {
			want = append(want, thinMessageLines(msg)...)
		}
		c.ui.update(func(v *thinView) {
			v.notice = fmt.Sprintf("full snapshot: %d messages, lines got/want %d/%d, exact ordered match: %t", len(full.LLM.Agent.Snapshot.Messages), len(v.lines), len(want), slices.Equal(v.lines, want))
		})
		return
	case line == "/interrupt":
		c.interrupt(ctx)
		return
	case strings.HasPrefix(line, "/"):
		notice("thin mode knows /focus <n|name>, /interrupt, /quit only")
		return
	}
	a := c.focused()
	var sent struct {
		LLM struct {
			Agent struct {
				// The message's ID: send returns AgentMessageID.
				Send string `json:"send"`
			} `json:"agent"`
		} `json:"llm"`
	}
	vars := c.vars(a)
	vars["message"] = line
	if err := c.do(ctx, thinSendQuery, "ThinSend", vars, &sent); err != nil {
		notice("send failed: " + err.Error())
		return
	}
	var resumed any
	if err := c.do(ctx, thinResumeQuery, "ThinResume", c.vars(a), &resumed); err != nil {
		notice("resume failed: " + err.Error())
		return
	}
	notice(fmt.Sprintf("sent %q to %s", clip(line, 40), a.name))
	c.poke()
}

func (c *thinController) interrupt(ctx context.Context) {
	a := c.focused()
	var out any
	if err := c.do(ctx, thinInterruptQuery, "ThinInterrupt", c.vars(a), &out); err != nil && c.ui != nil {
		c.ui.update(func(v *thinView) { v.notice = "interrupt failed: " + err.Error() })
	}
	c.poke()
}

// setFocus focuses a roster entry by its 1-based number or name, dropping
// the previous agent's rendered conversation.
func (c *thinController) setFocus(arg string) error {
	list, _ := c.roster()
	var target *thinAgent
	if n, err := strconv.Atoi(arg); err == nil && n >= 1 && n <= len(list) {
		target = list[n-1]
	} else {
		for _, a := range list {
			if a.name == arg || a.handle == arg {
				target = a
				break
			}
		}
	}
	if target == nil {
		return fmt.Errorf("no agent %q", arg)
	}
	c.mu.Lock()
	c.focus = target.handle
	c.focusGen++
	c.epoch = 0
	c.fetched = 0
	c.mu.Unlock()
	if c.ui != nil {
		c.ui.update(func(v *thinView) { v.lines = nil })
	}
	c.pushRoster()
	return nil
}

func (c *thinController) cycleFocus() {
	list, focus := c.roster()
	for i, a := range list {
		if a.handle == focus {
			_ = c.setFocus(strconv.Itoa((i+1)%len(list) + 1))
			c.poke()
			return
		}
	}
}

// run drives the client until the user quits or ctx ends.
func (c *thinController) run(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, quit := context.WithCancel(ctx)
	defer quit()
	c.quit = quit
	setThinControlListener(c.onControl)
	defer setThinControlListener(nil)

	if host, ok := Frontend.(idtui.CommandFrontend); ok && host.Live() {
		c.ui = newThinUI(host, func(line string) { go c.command(ctx, line) }, func(key string) bool {
			switch key {
			case "ctrl+d":
				quit()
			case "ctrl+c":
				go c.interrupt(ctx)
			case "tab":
				go c.cycleFocus()
			default:
				return false
			}
			return true
		})
	} else {
		c.out = out
		go func() {
			sc := bufio.NewScanner(in)
			for sc.Scan() {
				c.command(ctx, sc.Text())
			}
			quit()
		}()
	}
	c.pushRoster()
	if err := c.fetch(ctx); err != nil {
		return err
	}
	markPromptReady(ctx, "thin")
	if c.ui != nil {
		ms := time.Since(protoProcessStart).Milliseconds()
		c.ui.update(func(v *thinView) { v.ready = fmt.Sprintf("thin client · ready +%dms", ms) })
	}

	// Control records drive fetches; the ticker covers an engine that sends
	// none, polling the state only and fetching when it moved.
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	lastState := ""
	for {
		select {
		case <-ctx.Done():
			if c.ui != nil {
				c.ui.update(func(v *thinView) { v.final = true })
			}
			return nil
		case <-c.wake:
		case <-ticker.C:
			if c.ui != nil {
				// Approvals arrive outside the view's own updates.
				c.ui.update(func(*thinView) {})
			}
			a := c.focused()
			var st struct {
				LLM struct {
					Agent struct {
						State string `json:"state"`
					} `json:"agent"`
				} `json:"llm"`
			}
			if err := c.do(engine.ContextWithTelemetrySuppression(ctx), thinStateQuery, "ThinState", c.vars(a), &st); err != nil {
				continue
			}
			if st.LLM.Agent.State == lastState && st.LLM.Agent.State != "RUNNING" {
				continue
			}
			lastState = st.LLM.Agent.State
		}
		if err := c.fetch(ctx); err != nil && ctx.Err() == nil && c.ui != nil {
			c.ui.update(func(v *thinView) { v.notice = "fetch failed: " + firstLine(err.Error()) })
		}
	}
}

// thinUI is the command view's controller side.
type thinUI struct {
	view   *thinView
	handle idtui.ViewHandle
}

func newThinUI(host idtui.CommandFrontend, submit func(string), key func(string) bool) *thinUI {
	view := &thinView{submit: submit, key: key}
	ui := &thinUI{view: view}
	ui.handle = host.SetView(func(ctx idtui.ViewContext) idtui.CommandView {
		view.vctx = ctx
		return view
	})
	return ui
}

func (ui *thinUI) update(fn func(*thinView)) {
	ui.handle.Update(func() { fn(ui.view) })
}

// thinView renders the roster, the tail of the focused conversation that
// fits, a status line and the input line.
type thinView struct {
	tuist.Compo

	roster string
	lines  []string
	status string
	notice string
	ready  string
	input  []rune
	final  bool

	submit func(string)
	key    func(string) bool
	vctx   idtui.ViewContext
}

// ReclaimsFocus asks the frontend to hand focus back here after an
// approval is answered.
func (v *thinView) ReclaimsFocus() bool { return true }

var _ idtui.CommandView = (*thinView)(nil)
var _ tuist.Interactive = (*thinView)(nil)

func (v *thinView) SetFinal(final bool) {
	v.final = final
	v.Update()
}

func (v *thinView) Render(ctx tuist.Context) {
	width := max(ctx.Width, 20)
	height := ctx.ScreenHeight()
	dim := lipgloss.NewStyle().Foreground(lipgloss.BrightBlack)
	header := []string{ansi.Truncate(v.roster, width, "…")}
	footer := []string{
		dim.Render(ansi.Truncate(v.status, width, "…")),
	}
	if v.notice != "" {
		footer = append(footer, ansi.Truncate(v.notice, width, "…"))
	}
	if !v.final {
		footer = append(footer, "› "+string(v.input)+"█",
			dim.Render(ansi.Truncate(v.ready+" · enter send · tab focus · ctrl+c interrupt · ctrl+d quit", width, "…")))
	}
	var approvals []tuist.Component
	if v.vctx != nil {
		approvals = v.vctx.PendingApprovals()
	}
	if len(approvals) > 0 {
		footer = append([]string{lipgloss.NewStyle().Foreground(lipgloss.Yellow).Render(
			fmt.Sprintf("%d approval(s) pending · alt+a to answer", len(approvals)))}, footer...)
	}
	// The frontend's own keymap line (and a blank) render below the view;
	// approvals get a dozen lines.
	avail := height - len(header) - len(footer) - 2 - 12*len(approvals)
	if avail < 3 || v.final {
		avail = max(avail, 3)
	}
	// Wrap from the end until the screen is full.
	var body []string
	for i := len(v.lines) - 1; i >= 0 && len(body) < avail; i-- {
		wrapped := strings.Split(ansi.Wrap(v.lines[i], width, ""), "\n")
		body = append(wrapped, body...)
	}
	if len(body) > avail {
		body = body[len(body)-avail:]
	}
	for len(body) < avail && !v.final {
		body = append([]string{""}, body...)
	}
	ctx.Lines(header...)
	ctx.Lines(body...)
	for _, a := range approvals {
		v.RenderChild(ctx, a)
	}
	ctx.Lines(footer...)
}

func (v *thinView) HandleKeyPress(_ tuist.Context, ev uv.KeyPressEvent) bool {
	k := uv.Key(ev)
	keyStr := k.String()
	if v.key != nil && v.key(keyStr) {
		return true
	}
	switch {
	case k.Code == uv.KeyEnter && k.Mod == 0:
		line := string(v.input)
		v.input = nil
		v.notice = ""
		if v.submit != nil {
			v.submit(line)
		}
	case k.Code == uv.KeyBackspace:
		if len(v.input) > 0 {
			v.input = v.input[:len(v.input)-1]
		}
	case k.Code == 'u' && k.Mod == uv.ModCtrl:
		v.input = nil
	case k.Text != "" && !k.Mod.Contains(uv.ModCtrl) && !k.Mod.Contains(uv.ModAlt):
		v.input = append(v.input, []rune(k.Text)...)
	default:
		return false
	}
	v.Update()
	return true
}
