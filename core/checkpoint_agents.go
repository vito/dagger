package core

// Local recovery experiment. This is a cut of the session registry, not a
// transaction with the outside world. The caller must stop admitting work
// while committing the cut, and activate a single restored copy. Nothing
// here can deduplicate effects made after that cut (or by a different copy).

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/agentcontrol"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

const checkpointRosterVersion = 1

type checkpointRoster struct {
	Version int               `json:"version"`
	Agents  []checkpointAgent `json:"agents"`
}

type checkpointAgent struct {
	Handle        string                            `json:"handle"`
	Name          string                            `json:"name"`
	Parent        string                            `json:"parent,omitempty"`
	Conversation  snapshotEdge                      `json:"conversation"`
	Baseline      *snapshotEdge                     `json:"baseline,omitempty"`
	State         AgentState                        `json:"state"`
	Held          bool                              `json:"held,omitempty"`
	IdleEventDue  bool                              `json:"idleEventDue,omitempty"`
	Subscriptions map[string]checkpointSubscription `json:"subscriptions,omitempty"`
	// Permanent records in enqueue order. Position i has public ref #(i+1);
	// unresolved records form the FIFO, not a second copy of its messages.
	Messages []checkpointMessage `json:"messages,omitempty"`
}

type checkpointSubscription struct {
	States []AgentState `json:"states"`
	Last   AgentState   `json:"last"`
}

type checkpointMessage struct {
	Text     string               `json:"text,omitempty"`
	Content  []*LLMContentBlock   `json:"content,omitempty"`
	Origin   *LLMMessageOrigin    `json:"origin,omitempty"`
	Sender   string               `json:"sender,omitempty"`
	Delivery AgentMessageDelivery `json:"delivery"`
	Consumed bool                 `json:"consumed,omitempty"`
	Resolved bool                 `json:"resolved,omitempty"`
	Reply    string               `json:"reply,omitempty"`
}

// Immutable references selected under the same locks as the mailbox facts.
// The baseline describes a client synchronization, not the agent's latest edit.
type checkpointTip struct {
	conversation dagql.ObjectResult[*LLM]
	baseline     dagql.ObjectResult[*Workspace]
}

func CaptureCheckpointAgents(ctx context.Context, put func(string, dagql.AnyObjectResult) (snapshotEdge, error)) (*checkpointRoster, error) {
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	ars, err := q.Agents(ctx)
	if err != nil {
		return nil, err
	}
	cut, tips, err := ars.checkpointCut()
	if err != nil {
		return nil, err
	}
	return freezeCheckpointCut(cut, tips, put)
}

func freezeCheckpointCut(graph checkpointRoster, tips []checkpointTip, put func(string, dagql.AnyObjectResult) (snapshotEdge, error)) (*checkpointRoster, error) {
	if err := graph.validateFacts(); err != nil {
		return nil, err
	}
	for i, tip := range tips {
		a := &graph.Agents[i]
		if tip.baseline.Self() != nil {
			ref, err := put(a.Handle+":baseline", tip.baseline)
			if err != nil {
				return nil, fmt.Errorf("agent %q synchronization baseline: %w", a.Name, err)
			}
			a.Baseline = &ref
		}
		ref, err := put(a.Handle, tip.conversation)
		if err != nil {
			return nil, fmt.Errorf("agent %q conversation: %w", graph.Agents[i].Name, err)
		}
		if ref.Empty() {
			return nil, errors.New("empty conversation reference")
		}
		graph.Agents[i].Conversation = ref
	}
	return &graph, nil
}

func (ars *AgentRuntimes) checkpointCut() (checkpointRoster, []checkpointTip, error) {
	return ars.checkpointCutFor("")
}

func (ars *AgentRuntimes) checkpointCutFor(rotationClient string) (checkpointRoster, []checkpointTip, error) {
	var graph checkpointRoster
	ars.mu.Lock()
	defer ars.mu.Unlock()
	if ars.closing || len(ars.entries) == 0 {
		return graph, nil, errors.New("checkpoint capture needs an open nonempty agent registry")
	}
	keys := slices.Sorted(maps.Keys(ars.entries))
	for _, k := range keys {
		rt := ars.entries[k]
		if !rt.mu.TryLock() {
			return graph, nil, fmt.Errorf("agent %q: %w", k, errCheckpointBusy)
		}
		defer rt.mu.Unlock()
	}
	ars.waitsMu.Lock()
	defer ars.waitsMu.Unlock()
	if len(ars.waits) != 0 {
		return graph, nil, errors.New("agent waits are in flight")
	}
	graph.Version = checkpointRosterVersion
	var tips []checkpointTip
	for _, k := range keys {
		rt := ars.entries[k]
		if rotationClient != "" && (rt.controlOrigin != rotationClient || (rt.started && rt.loopClientID != rotationClient) || rt.stateLocked() != AgentStateIdle || len(rt.mailbox) != 0 || rt.syncedWorkspace.Self() == nil) {
			return graph, nil, fmt.Errorf("agent %q is not idle with a verified main-client route and save boundary", rt.name)
		}
		a, err := rt.checkpointAgentLocked()
		if err != nil {
			return graph, nil, fmt.Errorf("agent %q: %w", rt.name, err)
		}
		graph.Agents = append(graph.Agents, a)
		tips = append(tips, checkpointTip{rt.last, rt.syncedWorkspace})
	}
	return graph, tips, nil
}

func (rt *AgentRuntime) checkpointAgentLocked() (checkpointAgent, error) {
	state := rt.stateLocked()
	a := checkpointAgent{Handle: rt.key, Name: rt.name, Parent: rt.parentHandle, State: state, Held: rt.held, IdleEventDue: rt.idleEventDue}
	switch {
	case rt.exporting:
		return a, errors.New("workspace export in progress")
	case rt.closing || rt.stopRequested || rt.done:
		return a, errors.New("cannot checkpoint a closing or terminal agent")
	case rt.composing || rt.composeErr != nil:
		return a, errors.New("not at a committed composition boundary")
	case rt.stepping || rt.draining || rt.turnOpen || len(rt.consumed) != 0 || rt.edit != nil:
		return a, errors.New("not at a committed turn boundary")
	case rt.eventDispatchRunning || len(rt.eventQueue) != 0:
		return a, errors.New("lifecycle event in flight at checkpoint boundary")
	case state != AgentStateIdle && state != AgentStatePaused:
		return a, fmt.Errorf("cannot checkpoint state %s", state)
	}
	if rt.last.Self() == nil || rt.last.Self().OwnerAgentHandle != rt.key {
		return a, errors.New("missing or mismatched committed conversation")
	}
	if err := a.checkDormantTip(rt.last.Self()); err != nil {
		return a, err
	}
	a.Subscriptions = map[string]checkpointSubscription{}
	for handle, sub := range rt.subs {
		a.Subscriptions[handle] = checkpointSubscription{slices.Sorted(maps.Keys(sub.states)), sub.last}
	}
	if uint64(len(rt.messages)) != rt.msgSeq {
		return a, errors.New("message sequence has a gap")
	}
	var fifo []string
	for i := range len(rt.messages) {
		ref := messageRef(uint64(i) + 1)
		rec := rt.messages[ref]
		if rec == nil || rec.seq != uint64(i)+1 || rec.deliveryErr != nil || rec.err != nil {
			return a, fmt.Errorf("missing or unsuccessful message %s is unsupported", ref)
		}
		if !rec.resolved {
			fifo = append(fifo, ref)
		}
		a.Messages = append(a.Messages, checkpointMessage{Text: rec.text, Content: rec.content, Origin: rec.origin, Sender: rec.sender, Delivery: rec.delivery, Consumed: rec.consumed, Resolved: rec.resolved, Reply: rec.reply})
	}
	if !slices.Equal(rt.mailbox, fifo) {
		return a, errors.New("message evidence disagrees with mailbox FIFO")
	}
	return a, nil
}

// An unstarted restored loop must not pass through a spurious IDLE while
// unpausing a suspended model request. Only the mailbox (or a held reseed)
// can contain outstanding input in this prototype.
func (a checkpointAgent) checkDormantTip(tip *LLM) error {
	if tip.HasPending() && !a.Held {
		return errors.New("unheld pending conversation input is not a quiescent checkpoint cut")
	}
	return nil
}

func (r checkpointRoster) validate() error {
	for _, a := range r.Agents {
		if a.Conversation.Empty() {
			return fmt.Errorf("agent %q has no conversation reference", a.Handle)
		}
	}
	return r.validateFacts()
}

func (r checkpointRoster) validateFacts() error {
	if r.Version != checkpointRosterVersion || len(r.Agents) == 0 {
		return errors.New("invalid checkpoint roster version or empty roster")
	}
	roster := map[string]*checkpointAgent{}
	for i := range r.Agents {
		a := &r.Agents[i]
		if a.Handle == "" || strings.Contains(a.Handle, ":") || roster[a.Handle] != nil || (a.State != AgentStateIdle && a.State != AgentStatePaused) {
			return fmt.Errorf("invalid or duplicate checkpoint agent %q", a.Handle)
		}
		roster[a.Handle] = a
	}
	for _, a := range r.Agents {
		seen := map[string]bool{a.Handle: true}
		for p := a.Parent; p != ""; p = roster[p].Parent {
			if roster[p] == nil || seen[p] {
				return fmt.Errorf("invalid lineage for %q at %q", a.Handle, p)
			}
			seen[p] = true
		}
		for h, s := range a.Subscriptions {
			if h == a.Handle || roster[h] == nil || s.Last != a.State {
				return fmt.Errorf("invalid subscription on %q for %q", a.Handle, h)
			}
			for _, state := range s.States {
				switch state {
				case AgentStateIdle, AgentStatePaused, AgentStateStopped, AgentStateFailed, AgentStateWaitingInput, AgentStateRunning:
				default:
					return fmt.Errorf("unknown subscription state %q", state)
				}
			}
		}
		for i, m := range a.Messages {
			ref := messageRef(uint64(i) + 1)
			if err := ValidateLLMContent(m.Content); err != nil {
				return fmt.Errorf("invalid content on %s/%s: %w", a.Handle, ref, err)
			}
			for _, block := range m.Content {
				switch block.Kind {
				case LLMContentText, LLMContentImage, LLMContentAudio, LLMContentDocument:
				default:
					return fmt.Errorf("non-user content on %s/%s", a.Handle, ref)
				}
			}
			if m.Origin != nil {
				switch m.Origin.Kind {
				case LLMMessageOriginUser:
					if m.Sender != "" {
						return fmt.Errorf("unexpected user sender handle on %s/%s", a.Handle, ref)
					}
				case LLMMessageOriginAgent, LLMMessageOriginEvent:
					if m.Sender == "" {
						return fmt.Errorf("missing agent sender handle on %s/%s", a.Handle, ref)
					}
				default:
					return fmt.Errorf("invalid origin kind on %s/%s", a.Handle, ref)
				}
			}
			if m.Origin != nil && m.Origin.Ref != ref || m.Sender != "" && roster[m.Sender] == nil {
				return fmt.Errorf("invalid origin on %s/%s", a.Handle, ref)
			}
			if m.Resolved {
				if !m.Consumed || (m.Delivery != AgentMessageQueued && m.Delivery != AgentMessageStarted && m.Delivery != AgentMessageSteered) {
					return fmt.Errorf("invalid receipt on %s/%s", a.Handle, ref)
				}
			} else if a.State != AgentStatePaused || m.Consumed || m.Delivery != AgentMessageQueued || m.Reply != "" {
				return fmt.Errorf("unsupported pending delivery on %s/%s", a.Handle, ref)
			}
		}
	}
	return nil
}

// CheckpointAgentHandle converts only a schema-identified AgentID. Never replay
// a recorded recipe to discover the handle: even a seed can contain spawns.
func CheckpointAgentHandle(ctx context.Context, id *call.ID) (string, error) {
	if id == nil || id.Type() == nil || id.Type().NamedType() != "Agent" {
		return "", errors.New("expected typed Agent ID")
	}
	var handle, peerIncarnation string
	if id.IsHandle() {
		srv, err := CurrentDagqlServer(ctx)
		if err != nil {
			return "", err
		}
		obj, err := dagql.NewID[*Agent](id).Load(ctx, srv)
		if err != nil {
			return "", err
		}
		handle = obj.Self().Handle
	} else if id.Module() == nil {
		receiver := id.Receiver()
		switch {
		case id.Field() == "__agentReference" && receiver == nil:
		case id.Field() == "agent" && receiver != nil && receiver.Type() != nil && receiver.Type().NamedType() == "LLM":
		case id.Field() == "checkpoint_peer" && receiver == nil:
			if arg := id.Arg("incarnation"); arg != nil {
				peerIncarnation, _ = arg.Value().ToInput().(string)
			}
			if peerIncarnation == "" {
				return "", errors.New("missing checkpoint peer incarnation")
			}
		default:
			return "", errors.New("not a core agent reference recipe")
		}
		if arg := id.Arg("handle"); arg != nil {
			handle, _ = arg.Value().ToInput().(string)
		}
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return "", err
	}
	ars, err := q.Agents(ctx)
	if err != nil {
		return "", err
	}
	ars.mu.Lock()
	defer ars.mu.Unlock()
	if handle == "" || ars.entries[handle] == nil || (peerIncarnation != "" && ars.incarnation != peerIncarnation) {
		return "", fmt.Errorf("Agent ID does not name a roster member %q", handle)
	}
	return handle, nil
}

type checkpointPeersKey struct{}

// CheckpointAgentID returns a new engine-local ID from a validated roster. The
// staging context is private to get; these are references, not live entries.
func CheckpointAgentID(ctx context.Context, handle string) (*call.ID, error) {
	peers, _ := ctx.Value(checkpointPeersKey{}).(map[string]dagql.ObjectResult[*Agent])
	ref, ok := peers[handle]
	if !ok {
		return nil, fmt.Errorf("unknown checkpoint peer %q", handle)
	}
	return ref.ID()
}

// RestoreCheckpointAgents installs a complete dormant roster into a fresh session
// in one publication. No Notify, Send, Resume, spawn or composition is replayed.
// get is a synchronous private decoder; it must not publish partial values or
// leave work using staged bindings running on return, including on error.
func RestoreCheckpointAgents(ctx context.Context, r *checkpointRoster, get func(context.Context, snapshotEdge) (dagql.ObjectResult[*LLM], error), getWorkspace func(context.Context, snapshotEdge) (dagql.ObjectResult[*Workspace], error)) error {
	return restoreCheckpointAgents(ctx, r, checkpointBase{}, get, getWorkspace)
}

func restoreCheckpointAgents(ctx context.Context, r *checkpointRoster, base checkpointBase, get func(context.Context, snapshotEdge) (dagql.ObjectResult[*LLM], error), getWorkspace func(context.Context, snapshotEdge) (dagql.ObjectResult[*Workspace], error)) error {
	if r == nil {
		return errors.New("missing checkpoint roster")
	}
	if err := r.validate(); err != nil {
		return err
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return err
	}
	ars, err := q.Agents(ctx)
	if err != nil {
		return err
	}
	ars.mu.Lock()
	unavailable := ars.closing || len(ars.entries) != 0
	ars.mu.Unlock()
	if unavailable {
		return errors.New("checkpoint restore requires an empty open registry")
	}
	srv, err := CurrentDagqlServer(ctx)
	if err != nil {
		return err
	}
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return err
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return err
	}
	// An aborted attempt's results can remain physically cached. Never grant
	// that incarnation again, not even on a retry of the same image.
	ns := agentcontrol.Namespace{Trace: trace.SpanContextFromContext(ctx).TraceID().String(), Incarnation: uuid.NewString(), Session: md.SessionID}
	grants := make(map[dagql.SessionResourceHandle]any, len(r.Agents))
	for _, a := range r.Agents {
		grants[agentReferenceResource(ns.Incarnation, a.Handle)] = true
	}
	stage, err := cache.StageSessionResources(ctx, md.SessionID, md.ClientID, grants)
	if err != nil {
		return err
	}
	defer stage.Abort()
	published := false
	peers := map[string]dagql.ObjectResult[*Agent]{}
	for _, a := range r.Agents {
		value := &Agent{Handle: a.Handle, Name: a.Name}
		strArg := func(key, val string) *dagql.ResultCallArg {
			return &dagql.ResultCallArg{Name: key, Value: &dagql.ResultCallLiteral{Kind: dagql.ResultCallLiteralKindString, StringValue: val}}
		}
		frame := &dagql.ResultCall{
			Kind: dagql.ResultCallKindSynthetic, SyntheticOp: "checkpoint_peer",
			Type: dagql.NewResultCallType(value.Type()),
			Args: []*dagql.ResultCallArg{strArg("incarnation", ns.Incarnation), strArg("handle", a.Handle), strArg("name", a.Name)},
		}
		ref, err := dagql.NewObjectResultForCall(value, srv, frame)
		if err != nil {
			return err
		}
		ref, err = ref.WithSessionResourceHandle(ctx, agentReferenceResource(ns.Incarnation, a.Handle))
		if err != nil {
			return err
		}
		attached, err := cache.AttachResult(ctx, md.SessionID, srv, ref)
		if err != nil {
			return err
		}
		peers[a.Handle] = attached.(dagql.ObjectResult[*Agent])
	}
	loadCtx := context.WithValue(ctx, checkpointPeersKey{}, peers)
	entries := map[string]*AgentRuntime{}
	defer func() {
		if !published {
			for _, rt := range entries {
				rt.clientScopeLease.Release()
			}
		}
	}()
	for _, a := range r.Agents {
		llm, err := get(loadCtx, a.Conversation)
		if err != nil {
			return fmt.Errorf("restore agent %q: %w", a.Name, err)
		}
		if llm.Self() == nil || llm.Self().OwnerAgentHandle != a.Handle {
			return fmt.Errorf("restore agent %q: missing or mismatched conversation owner", a.Name)
		}
		if err := a.checkDormantTip(llm.Self()); err != nil {
			return fmt.Errorf("restore agent %q: %w", a.Name, err)
		}
		self := peers[a.Handle]
		rt := newAgentRuntime(ars, a.Handle, self)
		rt.seed, rt.last = llm, llm
		if a.Baseline != nil {
			if getWorkspace == nil {
				return errors.New("missing workspace baseline decoder")
			}
			rt.syncedWorkspace, err = getWorkspace(loadCtx, *a.Baseline)
			if err != nil {
				return fmt.Errorf("restore agent %q synchronization baseline: %w", a.Name, err)
			}
		}
		rt.parentHandle = a.Parent
		rt.restored = true
		rt.controlNamespace, rt.controlOrigin = ns, md.ClientID
		// Control records use the same seed-bearing public agent recipe as spawn.
		if err := srv.Select(ctx, llm, &rt.self, dagql.Selector{Field: "agent", Args: []dagql.NamedInput{{Name: "handle", Value: dagql.String(a.Handle)}, {Name: "name", Value: dagql.String(a.Name)}}}); err != nil {
			return err
		}
		digest, err := rt.self.RecipeDigest(ctx)
		if err != nil {
			return err
		}
		rt.controlCallDigest = digest.String()
		rt.create(ctx, a.State, "")
		rt.restoreCheckpointMailbox(a)
		_, lease, err := engine.DetachClientScope(ctx, engine.ClientLeaseAgentTombstone, a.Handle)
		if err != nil {
			return err
		}
		rt.clientScopeLease = lease
		entries[a.Handle] = rt
	}
	ars.mu.Lock()
	defer ars.mu.Unlock()
	if ars.closing || len(ars.entries) != 0 || (base.name != "" && ars.checkpoint.Load() != nil) {
		return errors.New("agent registry changed or checkpoint writer started during checkpoint restore")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := stage.Commit(); err != nil {
		return err
	}
	for _, a := range r.Agents {
		rt := entries[a.Handle]
		rt.control = newAgentControlPublisher(ctx)
		rt.publishControlLocked()
		for h, s := range a.Subscriptions {
			states := map[AgentState]bool{}
			for _, state := range s.States {
				states[state] = true
			}
			rt.installSubscriptionLocked(h, states, false)
			rt.subs[h].last = s.Last
		}
	}
	ars.entries, ars.incarnation, ars.restoredCheckpoint = entries, ns.Incarnation, base
	published = true
	ars.notifyCheckpoint()
	return nil
}

func (rt *AgentRuntime) restoreCheckpointMailbox(a checkpointAgent) {
	rt.held, rt.idleEventDue = a.Held, a.IdleEventDue
	for _, m := range a.Messages {
		rt.msgSeq++
		ref := messageRef(rt.msgSeq)
		rec := &agentMessageRecord{seq: rt.msgSeq, text: m.Text, content: m.Content, origin: m.Origin, sender: m.Sender, deliveryHint: m.Delivery, consumed: m.Consumed, deliveryReady: make(chan struct{}), done: make(chan struct{})}
		rt.messages[ref] = rec
		rt.finalizeDeliveryLocked(rec, m.Delivery, nil)
		if m.Resolved {
			rt.resolveLocked(rec, m.Reply, nil)
		} else {
			rt.mailbox = append(rt.mailbox, ref)
		}
	}
}
