package daggercmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"dagger.io/dagger"
	"dagger.io/dagger/core"
	"github.com/dagger/dagger/dagql/dagui"
	"github.com/dagger/dagger/dagql/idtui"
	"github.com/dagger/dagger/engine/agentcontrol"
	"github.com/dagger/dagger/engine/archive"
	"github.com/dagger/dagger/engine/client"
	"github.com/dagger/dagger/engine/slog"
	telemetry "github.com/dagger/otel-go"
	"go.opentelemetry.io/otel/trace"
)

// An interactive agent session does not hold its engine session open while
// nobody uses it. Once it has been idle for a while, the CLI closes the
// engine session ("parks" it) -- which lets the engine release everything
// the session held, its cache references above all -- and, when the user
// comes back, connects a new one under the same command span and re-hydrates
// the parked session's agents into it from the telemetry the frontend
// already holds ("rejoins"). It is `dagger agent --resume` without leaving
// the process or the trace.
//
// Parking is conservative: it waits until nothing is lost by it. Every agent
// is settled, nothing runs (no turn, no command, no service), no input is
// queued, and every conversation's work is saved to the checkout, since a
// rejoined conversation's save baseline is the state it was restored from.

const (
	// defaultAgentIdleDisconnect is how long a session stays connected with
	// nothing happening, by default.
	defaultAgentIdleDisconnect = 15 * time.Minute

	// agentParkRecheck is how soon a session that could not park when it
	// went idle is looked at again.
	agentParkRecheck = time.Minute

	// agentParkCheckTimeout bounds the engine round trips deciding whether
	// a session can park.
	agentParkCheckTimeout = time.Minute
)

// parkFrontend is what the parker needs from the frontend: the agents'
// control records and the call payloads to rebuild their conversations
// from, and whether a service is running.
type parkFrontend interface {
	idtui.AgentRestorer
	HasRunningService() bool
	// SetSessionParked keeps the roster from showing the agents a parked
	// session's teardown stops as stopped, until the rejoin restores them.
	SetSessionParked(sessionID string, parked bool)
}

// agentParker parks and rejoins one interactive agent session.
type agentParker struct {
	engine  *commandEngine
	handler *shellCallHandler
	fe      parkFrontend
	// ctx is the prompt's context, under the command's span: what a
	// rejoined session is set up under, whatever input woke it.
	ctx         context.Context
	traceID     string
	idle        time.Duration
	checkpoints bool // when enabled, parking requires a durable cut
	rotateTurns int  // private, checkpoint-only experiment; zero is off
	turns       int  // successful user turns on this connection, capped at rotateTurns
	shellUsed   bool // interactive shell jobs have no authoritative idle boundary

	// connMu serializes parking, rejoining, and work entering the engine.
	connMu         sync.Mutex
	parkedRevision string // protected by connMu; retained through failed rejoins
	resumeFold     func() // protected by connMu; held across a turn-rotated park
	abortRevision  string // uncertain seal: must confirm abandon before admission

	mu sync.Mutex
	// active counts the work in progress that entered the engine.
	active int
	// generation counts the work that started entering the engine, so that
	// a park can tell whether any did while it checked.
	generation uint64
	// parked is the ID of the engine session closed while idle; empty
	// while connected.
	parked  string
	timer   *time.Timer
	stopped bool
}

// Attempt rotation every ten completed turns unless overridden. This only
// applies with a checkpoint writer; never fall back to telemetry-only restore.
func agentRotateTurns(value string) int {
	if value == "" {
		return 10
	}
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func newAgentParker(ctx context.Context, eng *commandEngine, handler *shellCallHandler, idle time.Duration, rotateTurns int, checkpoints bool) *agentParker {
	if !checkpoints {
		rotateTurns = 0
	}
	if eng == nil || !eng.Reconnectable() || (idle <= 0 && rotateTurns == 0) {
		return nil
	}
	fe, ok := handler.frontend.(parkFrontend)
	if !ok {
		return nil
	}
	traceID := trace.SpanContextFromContext(ctx).TraceID()
	if !traceID.IsValid() {
		return nil
	}
	return &agentParker{
		engine:      eng,
		handler:     handler,
		fe:          fe,
		ctx:         ctx,
		traceID:     traceID.String(),
		idle:        idle,
		rotateTurns: rotateTurns,
		checkpoints: checkpoints,
	}
}

// engineGater is a frontend that starts engine work of its own (a span's
// terminal), which must hold the session open, and reconnect it, like the
// handler's.
type engineGater interface {
	SetEngineGate(func(context.Context) (*dagger.Client, func(), error))
}

// start starts counting idle time.
func (p *agentParker) start() {
	if p.rotateTurns > 0 {
		// Initial setup can already have scheduled a repaint, before the
		// gate existed. Later repaints coalesce into that same goroutine.
		s, _ := p.handler.llmMaybe()
		s.mu.Lock()
		for _, a := range s.agents {
			a.refreshL.Lock()
			if a.refreshInFlight {
				a.initialRefreshDone = p.handler.reserveRotationWork()
			}
			a.refreshL.Unlock()
		}
		s.mu.Unlock()
	}
	// The frontend's on-demand reads (folded spans, display text, a resumed
	// session's history) rejoin and hold the session like the rest.
	p.engine.setGate(p.enter)
	if gater, ok := p.fe.(engineGater); ok {
		gater.SetEngineGate(func(ctx context.Context) (*dagger.Client, func(), error) {
			leave, err := p.enter(ctx)
			if err != nil {
				return nil, nil, err
			}
			return p.handler.dag, leave, nil
		})
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armLocked(p.idle)
}

// stop stops parking, for good.
func (p *agentParker) stop() {
	p.engine.setGate(nil)
	if gater, ok := p.fe.(engineGater); ok {
		gater.SetEngineGate(nil)
	}
	p.connMu.Lock() // wait for any in-progress flush, close or rejoin
	defer p.connMu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = true
	p.releaseFold()
	if p.timer != nil {
		p.timer.Stop()
	}
}

// releaseFold allows pending fold reads to enter on the restored session,
// or settle at shutdown. Called with connMu held.
func (p *agentParker) releaseFold() {
	if p.resumeFold != nil {
		p.resumeFold()
		p.resumeFold = nil
	}
}

// isParked reports whether the engine session is closed while idle.
func (p *agentParker) isParked() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.parked != ""
}

func (p *agentParker) armLocked(d time.Duration) {
	p.scheduleLocked(d, false)
}

func (p *agentParker) scheduleLocked(d time.Duration, rotation bool) {
	if p.stopped || (!rotation && p.idle <= 0) {
		return
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	generation := p.generation
	p.timer = time.AfterFunc(d, func() { p.tryPark(generation, rotation) })
}

// Called with connMu and mu held; let new admissions announce themselves
// under mu while the seal is in flight. Only a positive acknowledgement
// with the same admission generation allows the caller to disconnect.
func (p *agentParker) sealParkLocked(generation uint64, approved string) error {
	p.mu.Unlock()
	sealed, err := finishParkCheckpoint(withEngineHeld(p.ctx), p.handler.dag, approved, true)
	p.mu.Lock()
	if err == nil && !sealed {
		return errors.New("prepared checkpoint no longer current")
	}
	if err == nil && p.generation == generation && p.ctx.Err() == nil {
		return nil
	}
	if err == nil {
		err = errors.New("park abandoned during checkpoint handoff")
	}
	// Even a lost response may have sealed the writer. Abandon by receipt;
	// if that reply is lost too, the next admission must confirm it first.
	p.abortRevision = approved
	p.mu.Unlock()
	abortErr := p.resolveParkAbort(p.ctx)
	p.mu.Lock()
	return errors.Join(err, abortErr)
}

// Called with connMu held. An ambiguous seal is not permission either to
// disconnect or to accept work on a possibly suspended checkpoint writer.
func (p *agentParker) resolveParkAbort(ctx context.Context) error {
	if p.abortRevision == "" {
		return nil
	}
	ok, err := finishParkCheckpoint(withEngineHeld(ctx), p.handler.dag, p.abortRevision, false)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("checkpoint writer did not confirm abandoned handoff")
	}
	p.abortRevision = ""
	return nil
}

// Called only after WithPromptInput returned successfully, while that input
// still owns an engine admission. The final leave schedules the cut; a
// concurrent command, turn, or frontend read gets to finish first.
func (p *agentParker) completedTurn() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.turns < p.rotateTurns {
		p.turns++
	}
}

// enter marks the start of work that needs the engine, rejoining first when
// the session is parked. The session does not park until the returned func
// is called.
func (p *agentParker) enter(ctx context.Context) (func(), error) {
	// Before waiting for connMu: a park whose checks are under way must not
	// close the session this work is about to use.
	p.mu.Lock()
	p.generation++
	p.mu.Unlock()
	p.connMu.Lock()
	defer p.connMu.Unlock()
	p.mu.Lock()
	parked, stopped := p.parked, p.stopped
	p.mu.Unlock()
	if parked != "" && stopped {
		// The prompt is over: what entered late connects nothing.
		return nil, errors.New("the session is closing")
	}
	if err := p.resolveParkAbort(ctx); err != nil {
		return nil, err
	}
	if parked != "" {
		if err := p.rejoin(ctx, parked); err != nil {
			return nil, err
		}
	}
	p.mu.Lock()
	p.active++
	if p.timer != nil {
		p.timer.Stop()
	}
	p.mu.Unlock()
	var once sync.Once
	return func() { once.Do(p.leave) }, nil
}

// reserveRotationWork covers the gap between scheduling asynchronous work
// and its goroutine entering the engine. It never waits for a reconnect on
// the event loop; the work itself still enters/rejoins as usual.
func (h *shellCallHandler) reserveRotationWork() func() {
	if h == nil || h.parker == nil || h.parker.rotateTurns == 0 {
		return func() {}
	}
	p := h.parker
	p.mu.Lock()
	p.generation++
	p.active++
	p.mu.Unlock()
	return p.leave
}

func (p *agentParker) leave() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.active--
	if p.active == 0 && p.parked == "" {
		if !p.shellUsed && p.rotateTurns > 0 && p.turns >= p.rotateTurns {
			p.scheduleLocked(0, true)
		} else {
			p.armLocked(p.idle)
		}
	}
}

// tryPark parks the session if it can, or looks again later.
//
// The checks run without connMu, so that input arriving meanwhile is not held
// up by them; any work entering since they started calls the park off.
func (p *agentParker) tryPark(generation uint64, rotation bool) {
	// Checking and preparing can themselves emit spans the TUI asks to
	// unfold. Finish earlier fold reads first, then defer new ones before
	// they can announce demand at the engine gate and invalidate the cut.
	var resumeFold func()
	if reads := p.engine.reads; rotation && reads != nil {
		var err error
		resumeFold, err = reads.holdFold(p.ctx)
		if err != nil {
			return
		}
		defer func() {
			if resumeFold != nil {
				resumeFold()
			}
		}()
	}
	p.mu.Lock()
	if p.stopped || p.parked != "" || p.active > 0 || p.generation != generation {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	sess := p.engine.Client()
	if sess == nil {
		return
	}
	// The checks' engine calls are plumbing, like the sidebar's.
	ctx, span := Tracer().Start(p.ctx, "checking whether the idle session can close", telemetry.Internal())
	ctx, cancel := context.WithTimeout(ctx, agentParkCheckTimeout)
	reason, retry := p.unparkable(ctx, sess.SessionID, rotation)
	if rotation && reason == "" {
		if err := checkRotationRoster(ctx, sess.Dagger()); err != nil {
			reason = err.Error()
		}
	}
	if rotation {
		// A refusal is not a reason to run an idle-time park early. The
		// next admission gets a new chance to settle the outstanding turn budget.
		retry = p.idle
	}
	cancel()
	span.End()
	if reason != "" {
		slog.Debug("keeping the idle engine session open", "reason", reason)
		p.mu.Lock()
		if p.active == 0 && p.generation == generation {
			p.armLocked(retry)
		}
		p.mu.Unlock()
		return
	}

	p.connMu.Lock()
	defer p.connMu.Unlock()
	p.mu.Lock()
	if p.stopped || p.parked != "" || p.active > 0 || p.generation != generation || p.engine.Client() != sess {
		// Something used the session since: it is not idle anymore.
		p.mu.Unlock()
		return
	}
	if p.checkpoints {
		// connMu keeps admission closed through the cut and Disconnect. A
		// rejected cut must keep the old runtime alive, not fall back to an
		// earlier checkpoint or a reconstructed recipe.
		p.mu.Unlock()
		if err := p.resolveParkAbort(p.ctx); err != nil {
			p.mu.Lock()
			p.armLocked(agentParkRecheck)
			p.mu.Unlock()
			slog.Warn("keeping the session connected: unresolved checkpoint handoff", "error", err)
			return
		}
		approved, err := flushParkCheckpoint(withEngineHeld(p.ctx), sess.Dagger(), rotation)
		p.mu.Lock()
		if err != nil {
			p.armLocked(agentParkRecheck)
			p.mu.Unlock()
			slog.Warn("keeping the idle session open: could not checkpoint", "error", err)
			return
		}
		if p.generation != generation || p.ctx.Err() != nil {
			p.mu.Unlock()
			return // new work is waiting; keep the session connected
		}
		if err := p.sealParkLocked(generation, approved); err != nil {
			p.armLocked(agentParkRecheck)
			p.mu.Unlock()
			slog.Debug("keeping the session connected", "reason", err)
			return
		}
		p.parkedRevision = approved
	}
	// Mark it parked before closing it: closing ends the session for good,
	// even when it reports an error, so the next input must rejoin.
	if reads := p.engine.reads; reads != nil {
		reads.rotationParked.Store(rotation)
	}
	p.resumeFold, resumeFold = resumeFold, nil
	p.parked = sess.SessionID
	p.turns = 0
	p.mu.Unlock()
	slog.Debug("closing the idle engine session", "session", sess.SessionID, "idle", p.idle)
	// What the hint printed at exit tells the user to resume from: decided
	// now, while the engine can still be asked.
	p.engine.noteResumable(p.checkpoints || resumeServable(p.ctx, archive.NewClient(client.EngineConn(sess)), p.traceID, cloudTraceConfigured))
	p.fe.SetSessionParked(sess.SessionID, true)
	if err := p.engine.Disconnect(); err != nil {
		slog.Warn("error closing the idle engine session", "error", err)
	}
}

// The trace can lag the registry, and portable live checkpoints intentionally
// restore on the destination's default route. Inspect *all* live tips before
// rotating. These three metadata fields use LLM.Route, not Endpoint: no secret
// lookup, inference, or provider connection is involved.
func checkRotationRoster(ctx context.Context, dag *dagger.Client) error {
	type route struct{ Model, Provider, ReasoningEffort string }
	var res struct {
		ServicesIdle bool
		Default      route
		Agents       []struct {
			State    string
			Snapshot route
			Baseline *struct{ Kind string }
		}
	}
	err := dag.Do(ctx, &dagger.Request{Query: `{
		servicesIdle: __agentCheckpointServicesIdle
		default: llm { model provider reasoningEffort }
		agents: __agentCheckpointAgents {
			state snapshot { model provider reasoningEffort }
			baseline: __agentWorkspaceBaseline { kind: __typename }
		}
	}`}, &dagger.Response{Data: &res})
	if err != nil {
		return fmt.Errorf("could not verify rotation roster: %w", err)
	}
	if !res.ServicesIdle {
		return errors.New("the engine has a starting or running service")
	}
	if len(res.Agents) == 0 || res.Default.Model == "" || res.Default.Provider == "" {
		return errors.New("no verifiable agent roster or default model route")
	}
	for _, a := range res.Agents {
		if a.State != "IDLE" {
			return errors.New("not every agent is idle")
		}
		if a.Baseline == nil || a.Baseline.Kind != "Workspace" {
			return errors.New("agent has no authoritative workspace save baseline")
		}
		if a.Snapshot != res.Default {
			return errors.New("agent uses a nondefault model, provider or reasoning effort")
		}
	}
	return nil
}

// unparkable says why the session cannot park now, and when to look again;
// "" when it can.
func (p *agentParker) unparkable(ctx context.Context, sessionID string, rotation bool) (string, time.Duration) {
	h := p.handler
	s, err := h.llmMaybe()
	if err != nil || s == nil || !s.Resumable() {
		return "no agent to restore", agentParkRecheck
	}
	h.queuedMsgMu.Lock()
	queued := len(h.queuedCommands) > 0 || !h.queuedMsg.Empty()
	h.queuedMsgMu.Unlock()
	if queued {
		return "input is queued", agentParkRecheck
	}
	if p.fe.HasRunningService() {
		// Closing the session would stop it, under whoever relies on it.
		return "a service is running", agentParkRecheck
	}

	agents, _ := parkedAgents(p.fe, sessionID, p.traceID)
	if len(agents) == 0 {
		return "no agent records yet", agentParkRecheck
	}
	recorded := make(map[string]bool, len(agents))
	var lastActivity time.Time
	for _, a := range agents {
		recorded[a.Handle] = true
		if a.Activity.After(lastActivity) {
			lastActivity = a.Activity
		}
		switch a.State {
		case "IDLE", "FAILED":
		case "STOPPED":
			// A tombstone the rejoin cannot rebuild is only left out of the
			// new session: its history stays in the trace.
			continue
		default:
			return fmt.Sprintf("agent %s is %s", a.Name, a.State), agentParkRecheck
		}
		if !p.checkpoints {
			entry := dagui.RestoreEntryFromControl(a)
			if _, err := resolveAnchor(p.fe, entry); err != nil {
				return fmt.Sprintf("agent %s cannot be restored: %v", a.Name, err), agentParkRecheck
			}
		}
	}
	// Idle counts from the agents' last activity too: a worker may have
	// finished long after the user last typed.
	if since := time.Since(lastActivity); !rotation && since < p.idle {
		return "an agent was active recently", p.idle - since
	}

	s.mu.Lock()
	conversations := slices.Clone(s.agents)
	s.mu.Unlock()
	for _, a := range conversations {
		a.agentL.Lock()
		handle, rt := a.agentHandle, a.agent
		a.agentL.Unlock()
		a.llmL.RLock()
		seeded := a.llm != nil
		a.llmL.RUnlock()
		if handle == "" {
			if seeded {
				// A conversation that has not started an agent has nothing
				// in the trace to restore it from.
				return fmt.Sprintf("conversation %s has no agent", a.name), agentParkRecheck
			}
			continue
		}
		if !recorded[handle] {
			return fmt.Sprintf("agent %s has no record in this session yet", a.name), agentParkRecheck
		}
		a.turnL.Lock()
		busy := a.turnCancel != nil || len(a.pending) > 0
		a.turnL.Unlock()
		if busy {
			return fmt.Sprintf("conversation %s has a turn in flight", a.name), agentParkRecheck
		}
		unlock, err := a.lockConversation(ctx)
		if err != nil {
			return "could not check conversation tunnels", agentParkRecheck
		}
		hasTunnels := len(a.tunnels) > 0
		unlock()
		if hasTunnels {
			// Tunnels are services of this session.
			return fmt.Sprintf("conversation %s has tunnels", a.name), agentParkRecheck
		}
		if rotation {
			// Dirty is safe only across a fresh cut that carries the actual
			// Ctrl+S baseline separately from the edited tip. Also verify
			// every server-side baseline in checkRotationRoster (including
			// agents this frontend has never focused).
			if !p.checkpoints || !s.checkpointBaselines || a.lastSynced() == nil {
				return fmt.Sprintf("conversation %s has no verified save baseline", a.name), agentParkRecheck
			}
			continue
		}
		if unsaved, err := conversationHasUnsavedWork(ctx, s, a, rt); err != nil {
			return fmt.Sprintf("could not compare conversation %s to its checkout: %v", a.name, err), agentParkRecheck
		} else if unsaved {
			// A rejoined conversation compares to the state it was restored
			// from: unsaved work would no longer show as changes to save.
			return fmt.Sprintf("conversation %s has unsaved changes", a.name), agentParkRecheck
		}
	}
	return "", 0
}

// conversationHasUnsavedWork reports whether the conversation's workspace
// differs from its save baseline: what Ctrl+S would save.
func conversationHasUnsavedWork(ctx context.Context, s *LLMSession, a *sessionAgent, rt agentRuntime) (bool, error) {
	baseline := a.lastSynced()
	if baseline == nil {
		return false, nil
	}
	llm, _ := a.llmSnapshot()
	if rt != nil {
		id, err := rt.SnapshotID(ctx)
		if err != nil {
			return false, err
		}
		llm = core.Ref[*core.LLM](core.NewQuery(s.dag), id)
	}
	if llm == nil {
		return false, nil
	}
	preview, err := previewWorkspaceChanges(ctx, s.dag, llm.Workspace(), baseline)
	if err != nil {
		var switched *workspaceSwitchedError
		if errors.As(err, &switched) {
			// Nothing to save to the checkout either way.
			return false, nil
		}
		return false, err
	}
	return len(preview.Files) > 0 || len(preview.Outgoing) > 0 || len(preview.Incoming) > 0, nil
}

// rejoin connects a new engine session and restores the parked session's
// agents and conversations into it.
func (p *agentParker) rejoin(ctx context.Context, parked string) (rerr error) {
	// Set up under the prompt's context, not the input's that woke the
	// session, but give up when the input does.
	rctx, cancel := context.WithCancelCause(p.ctx)
	defer cancel(nil)
	stop := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	defer stop()
	rctx, span := Tracer().Start(rctx, "reconnecting to the engine", telemetry.Reveal())
	defer telemetry.EndWithCause(span, &rerr)
	// The rejoin holds connMu: its own reads must not wait for it.
	rctx = withEngineHeld(rctx)

	sess, err := p.engine.Connect(rctx)
	if err != nil {
		return fmt.Errorf("reconnect to the engine: %w", err)
	}
	defer func() {
		if rerr != nil {
			// Start over on the next input: a partly restored session
			// can't be completed, since its re-hydrated agents refuse a
			// second re-hydration.
			if err := p.engine.Disconnect(); err != nil {
				slog.Warn("error closing the partly restored engine session", "error", err)
			}
		}
	}()
	// The engine continues the trace's archive and store with the new
	// session once the closed one has finished archiving, waiting for it as
	// the session connects.
	if err := p.handler.rejoinEngine(rctx, p.ctx, sess.Dagger(), p.fe, parked, p.traceID, p.checkpoints, p.parkedRevision); err != nil {
		return fmt.Errorf("restore the session's agents: %w", err)
	}
	p.mu.Lock()
	p.parked = ""
	p.parkedRevision = ""
	p.releaseFold()
	if reads := p.engine.reads; reads != nil {
		reads.rotationParked.Store(false)
	}
	p.mu.Unlock()
	// The restored agents have records of the new session; one the rejoin
	// skipped is as stopped as its record says.
	p.fe.SetSessionParked(parked, false)
	return nil
}

// rejoinEngine moves the shell to a new engine session, whose client is dag,
// and restores into it the agents and conversations of the parked session
// with ID parked: everything the shell held belongs to the closed session.
// baseCtx is the prompt's context, which the new conversations live under.
func (h *shellCallHandler) rejoinEngine(ctx, baseCtx context.Context, dag *dagger.Client, fe idtui.AgentRestorer, parked, traceID string, checkpoints bool, approved string) (rerr error) {
	old, _ := h.llmMaybe()
	if old == nil {
		return errors.New("no session to restore")
	}

	// As on explicit -r, a checkpoint supplies the agent's modules. Don't
	// serve the shell's current checkout into the replacement session: it
	// might contain different code now, even within the same CLI process.
	h.dag = dag
	h.lastResult = nil
	wd, oldwd := h.wd, h.oldwd
	h.modDefs.Clear()
	if checkpoints {
		h.noModule = true
		h.wd, h.oldwd = shellWorkdir{}, shellWorkdir{}
		if err := h.loadInitialDefs(ctx, false); err != nil {
			return err
		}
	} else if err := h.loadInitialDefs(ctx, true); err != nil {
		slog.Warn("could not load the module again; continuing with the core API", "error", err)
		h.modDefs.Clear()
		if err := h.loadInitialDefs(ctx, false); err != nil {
			return err
		}
	}
	if !checkpoints && h.initwd.Module == wd.Module {
		// Same module in the legacy rejoin: stay where the shell was.
		h.wd, h.oldwd = wd, oldwd
	}

	s, err := newRestoringLLMSession(baseCtx, dag, h, h.frontend)
	if err != nil {
		return err
	}
	defer func() {
		if rerr != nil {
			s.retire()
		}
	}()
	old.titleL.Lock()
	s.title, s.titleAttempted, s.titleGeneration = old.title, old.titleAttempted, old.titleGeneration
	old.titleL.Unlock()
	// A context visualizer the old session started serves whichever session
	// is in service: keep using it.
	old.contextVizL.Lock()
	s.contextVizURL = old.contextVizURL
	old.contextVizL.Unlock()
	target := &sessionRestore{dag: dag, session: s}
	focus := old.TargetAgentID()
	if checkpoints {
		if err := rejoinAgentCheckpoint(ctx, dag, traceID, approved); err != nil {
			return err
		}
		enabled, err := startAgentCheckpoints(ctx, dag)
		if err != nil {
			return err
		}
		if !enabled {
			return errors.New("automatic checkpoints unavailable for rejoined session")
		}
		// A competing writer may have won after the restore's head check.
		// Require a synchronous CAS from the restored base before accepting
		// input, not the async start notification's eventual result.
		if _, err := flushAgentCheckpoint(ctx, dag); err != nil {
			return fmt.Errorf("claim parked checkpoint: %w", err)
		}
		if err := attachCheckpointAgents(ctx, dag, target, focus); err != nil {
			return err
		}
	} else {
		agents, edges := parkedAgents(fe, parked, traceID)
		plan := appliedRestorePlan{rebuild: fe.EncodedIDForCallDigest}
		req := traceRestore{traceID: traceID}
		for _, a := range agents {
			plan.plan = append(plan.plan, dagui.RestoreEntryFromControl(a))
			if a.Handle == focus {
				req.agent = focus
			}
		}
		if err := executeRestoreGraph(ctx, plan, target, req, edges); err != nil {
			return err
		}
	}
	carryConversationState(old, s)
	old.retire()

	h.llmL.Lock()
	h.llmSession, h.llmErr = s, nil
	h.llmL.Unlock()
	if h.generateSessionTitle {
		s.onStep = func(a *sessionAgent) {
			h.promptL.Lock()
			initialPrompt := h.initialPrompt
			h.promptL.Unlock()
			s.ensureTitle(a, initialPrompt)
		}
	}
	if target := s.Target(); target != nil {
		target.updateReferencesPreview()
	}
	return nil
}

// carryConversationState gives each restored conversation the client-side
// state its predecessor in the closed session had: what the trace does not
// record, since it never reaches the engine.
func carryConversationState(old, s *LLMSession) {
	s.mu.Lock()
	restored := slices.Clone(s.agents)
	s.mu.Unlock()
	for _, a := range restored {
		a.agentL.Lock()
		handle := a.agentHandle
		a.agentL.Unlock()
		prev := old.agentByHandle(handle)
		if prev == nil {
			continue
		}
		a.autoCompactL.Lock()
		prev.autoCompactL.Lock()
		a.autoCompact = prev.autoCompact
		prev.autoCompactL.Unlock()
		a.autoCompactL.Unlock()
		a.references = slices.Clone(prev.references)
		a.prevContextTokens = prev.prevContextTokens
		a.prevStepContext = prev.prevStepContext
	}
}

// agentControlSource is the frontend's canonical agent control projection.
type agentControlSource interface {
	AgentControl() ([]agentcontrol.Agent, []agentcontrol.Subscription, error)
}

// parkedAgents returns the parked session's agents, by their latest control
// record in traceID, and its notification subscriptions between them.
func parkedAgents(fe agentControlSource, sessionID, traceID string) ([]agentcontrol.Agent, []agentcontrol.Subscription) {
	all, allEdges, err := fe.AgentControl()
	if err != nil {
		// An unusable record elsewhere in the trace (e.g. a restored
		// session's import) does not make this session's records unusable.
		slog.Debug("agent control records carry errors", "error", err)
	}
	latest := map[string]int{}
	var agents []agentcontrol.Agent
	for _, a := range all {
		if a.Session != sessionID || a.Trace != traceID {
			continue
		}
		if i, ok := latest[a.Handle]; ok {
			prev := agents[i]
			if a.Activity.After(prev.Activity) || (a.Activity.Equal(prev.Activity) && a.Revision > prev.Revision) {
				agents[i] = a
			}
			continue
		}
		latest[a.Handle] = len(agents)
		agents = append(agents, a)
	}
	namespaces := map[agentcontrol.Namespace]bool{}
	for _, a := range agents {
		namespaces[a.Namespace] = true
	}
	var edges []agentcontrol.Subscription
	for _, edge := range allEdges {
		if namespaces[edge.Namespace] && len(edge.States) > 0 {
			edges = append(edges, edge)
		}
	}
	return agents, edges
}
