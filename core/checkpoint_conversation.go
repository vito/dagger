package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/dagger/dagger/dagql"
)

type checkpointModelKey struct{}
type checkpointModel struct{ model, provider string }

// WithCheckpointModel opts a local capture or restore into live conversations.
// The selectors come from the destination, never the checkpoint. Empty
// selectors request the destination's configured default; without this
// explicit opt-in a reader or writer supports keyless recordings only.
// History is preserved verbatim: a destination consuming provider-specific
// content (e.g. signed thinking blocks) must support that content.
func WithCheckpointModel(ctx context.Context, model, provider string) context.Context {
	return context.WithValue(ctx, checkpointModelKey{}, checkpointModel{model, provider})
}

func checkpointRecordingEndpoint(model, provider, effort string) (*LLMEndpoint, error) {
	if provider != "" || !new(LLMRouter).isRecording(model) {
		return nil, fmt.Errorf("checkpoint: only keyless recording models without provider overrides are supported")
	}
	ep, err := new(LLMRouter).routeRecordingModel(model)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: invalid recorded model: %w", err)
	}
	ep.Model = model
	ep.ReasoningEffort = effort
	return ep, nil
}

type checkpointConversation struct {
	// Live carries no source routing data. Model, Provider and Effort
	// belong to the older, self-contained recording representation only.
	Live                           bool `json:"live,omitempty"`
	Model, Provider, Effort, Owner string
	NoDefaultPrompt                bool
	MaxSteps                       int
	Messages                       []*LLMMessage
	Workspace                      snapshotEdge
	Tools                          []checkpointTool
	Skills                         []checkpointSkill
	Expertise                      []snapshotEdge
}

func (d *checkpointConversation) liveDestination(ctx context.Context) (checkpointModel, error) {
	dst, ok := ctx.Value(checkpointModelKey{}).(checkpointModel)
	if !ok {
		return checkpointModel{}, fmt.Errorf("checkpoint: live conversation requires a local destination model binding")
	}
	if os.Getenv("_DAGGER_RECORDING_CHECKPOINT_DIR") != "" {
		return checkpointModel{}, fmt.Errorf("checkpoint: live conversations disabled on a recording-only engine")
	}
	if d.Model != "" || d.Provider != "" || d.Effort != "" {
		return checkpointModel{}, fmt.Errorf("checkpoint: unexpected source route on live conversation")
	}
	return dst, nil
}

type checkpointSkill struct {
	Value       snapshotEdge
	Owner       string
	Unavailable bool `json:"unavailable,omitempty"` // no producer, bytes, grant or locator
}
type checkpointTool struct {
	Value       snapshotEdge
	Owner, Type string
	Except      []string
	Version     int
}

// Identify an already-loaded module receiver holding the rejected resource.
// This is evidence for the diagnostic only: the same handle may also have
// contributed to messages, skills or other state. Never look up a recipe,
// inspect a capability binding, or print field names, values or handles.
func (l *LLM) checkpointToolHoldingSecret(rejected []dagql.SessionResourceHandle) string {
	if l == nil || l.mcp == nil {
		return ""
	}
	l.mcp.mu.Lock()
	defer l.mcp.mu.Unlock()
	for _, b := range l.mcp.boundTools {
		if b.object == nil {
			continue
		}
		mod, ok := dagql.UnwrapAs[*ModuleObject](b.object)
		if !ok || mod == nil {
			continue
		}
		for _, field := range mod.Fields {
			if s, ok := field.(dagql.ObjectResult[*Secret]); ok && s.Self() != nil && slices.Contains(rejected, s.Self().Handle) {
				return b.typeName()
			}
		}
	}
	return ""
}

func (w *CheckpointSnapshotWriter) conversation(ctx context.Context, res dagql.ObjectResult[*LLM]) (dagql.AnyObjectResult, error) {
	l := res.Self()
	if len(l.ComposingExpertise) != 0 {
		return nil, fmt.Errorf("checkpoint: composition still in progress")
	}
	m := l.mcp
	if m == nil || len(m.mcpServers) != 0 || m.standalone || m.scopeBase.Self() != nil || m.continuation.Self() != nil || m.selfLLM.Self() != nil || m.stateChanged || m.returned || m.lastResult != nil {
		return nil, fmt.Errorf("checkpoint: live or unsupported MCP state")
	}
	d := checkpointConversation{Owner: l.OwnerAgentHandle, NoDefaultPrompt: l.disableDefaultSystemPrompt, MaxSteps: l.maxSteps, Messages: l.Messages}
	_, local := ctx.Value(checkpointModelKey{}).(checkpointModel)
	if local && !l.checkpointRecordingOnly && os.Getenv("_DAGGER_RECORDING_CHECKPOINT_DIR") == "" {
		// The capturing client's configuration need not be the one that
		// served this conversation. Never guess that a default is live.
		if l.provider == "" && l.model == "" {
			return nil, fmt.Errorf("checkpoint: pin source model and provider before capturing a default route")
		}
		if l.provider == "" && new(LLMRouter).isRecording(l.model) {
			// This name may have been served by a local provider. Neither
			// the current config nor an endpoint memo from before a retry
			// can attest which backend returned the response.
			return nil, fmt.Errorf("checkpoint: ambiguous recording-shaped model; pin the live provider or use a recording-only engine")
		}
		d.Live = true
	} else {
		if _, err := checkpointRecordingEndpoint(l.model, l.provider, l.reasoningEffort); err != nil {
			return nil, err
		}
		d.Model, d.Effort = l.model, l.reasoningEffort
	}
	if w.opening != nil {
		// These directories are independent operands of this conversation,
		// even when an earlier slot selects from a later one. A selection
		// can freeze them on demand without broadening what the cut owns.
		roots := map[uint64]bool{}
		declare := func(d dagql.ObjectResult[*Directory]) error {
			if d.Self() != nil {
				id, err := d.ID()
				if err != nil {
					return err
				}
				roots[id.EngineResultID()] = true
			}
			return nil
		}
		for _, sk := range m.skillDirs {
			if err := declare(sk.Directory); err != nil {
				return nil, err
			}
		}
		for _, b := range m.boundTools {
			if b.object == nil && b.id != nil && b.id.IsHandle() && b.typeName() == "Directory" {
				roots[b.id.EngineResultID()] = true
			}
			if d, ok := b.object.(dagql.ObjectResult[*Directory]); ok {
				if err := declare(d); err != nil {
					return nil, err
				}
			}
		}
		ctx = context.WithValue(ctx, checkpointSelectionRoots{}, roots)
		ctx = context.WithValue(ctx, checkpointBindingMemo{}, map[uint64]snapshotEdge{})
	}
	var err error
	if m.workspace.Self() != nil {
		d.Workspace, err = w.edge(ctx, m.workspace)
		if err != nil {
			return nil, fmt.Errorf("workspace: %w", err)
		}
	}
	for _, b := range m.boundTools {
		obj := b.object
		if obj == nil {
			if b.id == nil || !b.id.IsHandle() {
				return nil, fmt.Errorf("checkpoint: lazy tool recipe for %s not portable", b.typeName())
			}
			obj, err = w.srv.Load(ctx, b.id)
			if err != nil {
				return nil, err
			}
		}
		s, err := w.bindingEdge(ctx, obj)
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", b.typeName(), err)
		}
		d.Tools = append(d.Tools, checkpointTool{s, b.Owner, b.typeName(), b.Except, b.Version})
	}
	for i, sk := range m.skillDirs {
		s := checkpointSkill{Owner: sk.Owner, Unavailable: sk.unavailable}
		if !s.Unavailable {
			s.Value, err = w.bindingEdge(ctx, sk.Directory)
			if w.opening != nil && (errors.Is(err, errCheckpointSessionResource) || errors.Is(err, errCheckpointPendingProducer)) {
				// Keep the position and composition ownership. Don't guess which
				// credential to inject or execute the producer to discover names.
				s.Unavailable = true
			} else if err != nil {
				return nil, fmt.Errorf("skill directory %d: %w", i+1, err)
			}
		}
		d.Skills = append(d.Skills, s)
	}
	for _, e := range l.Expertise {
		s, err := w.edge(ctx, e)
		if err != nil {
			return nil, fmt.Errorf("expertise: %w", err)
		}
		d.Expertise = append(d.Expertise, s)
	}
	return freezePayload(ctx, w, &d)
}
func (r *CheckpointSnapshotReader) conversation(ctx context.Context, d *checkpointConversation) (out dagql.ObjectResult[*LLM], err error) {
	for i, m := range d.Messages {
		if m == nil {
			return out, fmt.Errorf("nil message %d", i)
		}
		if err := ValidateLLMContent(m.Content); err != nil {
			return out, err
		}
	}
	l := &LLM{maxSteps: d.MaxSteps, disableDefaultSystemPrompt: d.NoDefaultPrompt, OwnerAgentHandle: d.Owner, Messages: d.Messages, mcp: newMCP(), endpointMtx: new(sync.Mutex)}
	if d.Live {
		dst, err := d.liveDestination(ctx)
		if err != nil {
			return out, err
		}
		// Pin model and provider using only the destination's metadata.
		// Endpoint (including credential lookup and tunnel construction)
		// remains lazy until the restored agent actually needs inference.
		if r.router == nil {
			q, err := CurrentQuery(ctx)
			if err != nil {
				return out, err
			}
			r.router, err = loadLLMRouter(ctx, q)
			if err != nil {
				return out, err
			}
		}
		l.model, l.provider = dst.model, dst.provider
		if l.model == "" {
			l.model, l.provider, err = r.router.defaultLLMRoute(l.provider)
			if err != nil {
				return out, err
			}
			if l.model == "" {
				return out, fmt.Errorf("checkpoint: no destination model configured")
			}
		}
		route, err := r.router.Route(l.model, l.provider)
		if err != nil {
			return out, fmt.Errorf("checkpoint: destination model: %w", err)
		}
		if route.Model == "" {
			return out, fmt.Errorf("checkpoint: no destination model configured")
		}
		// Keep the selector for aliases/prefixes; a resolved model ID is
		// not another selector (e.g. openai-codex/gpt resolves to gpt).
		l.provider = string(route.Provider)
		if _, recording := route.Client.(*RecordedResponseProvider); recording {
			// Choosing a recording destination opts this restored tip into
			// recording-only mode, just like loading an offline receipt.
			l.model, l.checkpointRecordingOnly = route.Model, true
		}
	} else {
		if _, err := checkpointRecordingEndpoint(d.Model, d.Provider, d.Effort); err != nil {
			return out, err
		}
		l.model, l.provider, l.reasoningEffort = d.Model, d.Provider, d.Effort
		l.checkpointRecordingOnly = true
	}
	l.mcp.ownerAgent = d.Owner
	if !d.Workspace.Empty() {
		v, err := r.valueOfType(ctx, d.Workspace, "Workspace")
		if err != nil {
			return out, err
		}
		ws, ok := v.(dagql.ObjectResult[*Workspace])
		if !ok {
			return out, fmt.Errorf("checkpoint: wrong workspace type")
		}
		l.mcp.workspace = ws
	}
	for _, s := range d.Expertise {
		o, err := r.valueOfType(ctx, s, "Expertise")
		if err != nil {
			return out, err
		}
		e, ok := o.(dagql.ObjectResult[*Expertise])
		if !ok {
			return out, fmt.Errorf("checkpoint: expected expertise")
		}
		l.Expertise = append(l.Expertise, e)
	}
	for _, t := range d.Tools {
		o, err := r.valueOfType(ctx, t.Value, t.Type)
		if err != nil {
			return out, err
		}
		if t.Type != o.Type().Name() {
			return out, fmt.Errorf("checkpoint: tool type mismatch %q != %q", t.Type, o.Type().Name())
		}
		srv := r.srv
		if m, ok := dagql.UnwrapAs[*ModuleObject](o); ok {
			if m.Module.Self() == nil || m.Module.Self().Deps == nil {
				return out, fmt.Errorf("checkpoint: missing defining module of %s", t.Type)
			}
			srv, err = m.Module.Self().Deps.Append(NewUserMod(m.Module)).Schema(ctx)
			if err != nil {
				return out, err
			}
		}
		class, ok := srv.ObjectType(t.Type)
		if !ok {
			return out, fmt.Errorf("checkpoint: cannot resolve defining class %s", t.Type)
		}
		o, err = class.New(o)
		if err != nil {
			return out, err
		}
		l.mcp = l.mcp.withToolsOwner(o, srv.Schema(), t.Except, t.Owner, t.Version)
	}
	for _, s := range d.Skills {
		if s.Unavailable {
			if !s.Value.Empty() {
				return out, errors.New("unavailable skill directory carries a value")
			}
			l.mcp.skillDirs = append(l.mcp.skillDirs, ownedSkillDirectory{Owner: s.Owner, unavailable: true})
			continue
		}
		o, err := r.valueOfType(ctx, s.Value, "Directory")
		if err != nil {
			return out, err
		}
		dir, ok := o.(dagql.ObjectResult[*Directory])
		if !ok {
			return out, fmt.Errorf("checkpoint: expected skill Directory")
		}
		l.mcp = l.mcp.withSkillsOwner(dir, s.Owner)
	}
	return checkpointAttach(ctx, r.srv, l)
}

func (*checkpointConversation) snapshotName() string { return "FrozenConversation" }
func (p *checkpointConversation) snapshotEdges(visit snapshotEdgeVisitor) error {
	if !p.Workspace.Empty() {
		if err := visit(&p.Workspace, "Workspace"); err != nil {
			return err
		}
	}
	for i := range p.Tools {
		if err := visit(&p.Tools[i].Value, p.Tools[i].Type); err != nil {
			return err
		}
	}
	for i := range p.Skills {
		if p.Skills[i].Unavailable {
			if !p.Skills[i].Value.Empty() {
				return errors.New("unavailable skill directory carries a value")
			}
			continue
		}
		if err := visit(&p.Skills[i].Value, "Directory"); err != nil {
			return err
		}
	}
	for i := range p.Expertise {
		if err := visit(&p.Expertise[i], "Expertise"); err != nil {
			return err
		}
	}
	return nil
}
