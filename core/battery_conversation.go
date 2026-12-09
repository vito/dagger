package core

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/dagger/dagger/dagql"
)

type batteryModelKey struct{}
type batteryModel struct{ model, provider string }

// WithBatteryModel opts a local capture or restore into live conversations.
// The selectors come from the destination, never the checkpoint. Empty
// selectors request the destination's configured default; without this
// explicit opt-in a reader or writer supports keyless recordings only.
// History is preserved verbatim: a destination consuming provider-specific
// content (e.g. signed thinking blocks) must support that content.
func WithBatteryModel(ctx context.Context, model, provider string) context.Context {
	return context.WithValue(ctx, batteryModelKey{}, batteryModel{model, provider})
}

func batteryRecordingEndpoint(model, provider, effort string) (*LLMEndpoint, error) {
	if provider != "" || !new(LLMRouter).isRecording(model) {
		return nil, fmt.Errorf("battery: only keyless recording models without provider overrides are supported")
	}
	ep, err := new(LLMRouter).routeRecordingModel(model)
	if err != nil {
		return nil, fmt.Errorf("battery: invalid recorded model: %w", err)
	}
	ep.Model = model
	ep.ReasoningEffort = effort
	return ep, nil
}

type batteryConversation struct {
	// Live carries no source routing data. Model, Provider and Effort
	// belong to the older, self-contained recording representation only.
	Live                           bool `json:"live,omitempty"`
	Model, Provider, Effort, Owner string
	NoDefaultPrompt                bool
	MaxSteps                       int
	Messages                       []*LLMMessage
	Workspace                      snapshotEdge
	Tools                          []batteryTool
	Skills                         []batterySkill
	Expertise                      []snapshotEdge
}

func (d *batteryConversation) liveDestination(ctx context.Context) (batteryModel, error) {
	dst, ok := ctx.Value(batteryModelKey{}).(batteryModel)
	if !ok {
		return batteryModel{}, fmt.Errorf("battery: live conversation requires a local destination model binding")
	}
	if os.Getenv("_DAGGER_BATTERY_DIR") != "" {
		return batteryModel{}, fmt.Errorf("battery: live conversations disabled on a recording-only engine")
	}
	if d.Model != "" || d.Provider != "" || d.Effort != "" {
		return batteryModel{}, fmt.Errorf("battery: unexpected source route on live conversation")
	}
	return dst, nil
}

type batterySkill struct {
	Value snapshotEdge
	Owner string
}
type batteryTool struct {
	Value       snapshotEdge
	Owner, Type string
	Except      []string
	Version     int
}

func (w *BatteryWriter) conversation(ctx context.Context, res dagql.ObjectResult[*LLM]) (dagql.AnyObjectResult, error) {
	l := res.Self()
	if len(l.ComposingExpertise) != 0 {
		return nil, fmt.Errorf("battery: composition still in progress")
	}
	m := l.mcp
	if m == nil || len(m.mcpServers) != 0 || m.standalone || m.scopeBase.Self() != nil || m.continuation.Self() != nil || m.selfLLM.Self() != nil || m.stateChanged || m.returned || m.lastResult != nil {
		return nil, fmt.Errorf("battery: live or unsupported MCP state")
	}
	d := batteryConversation{Owner: l.OwnerAgentHandle, NoDefaultPrompt: l.disableDefaultSystemPrompt, MaxSteps: l.maxSteps, Messages: l.Messages}
	_, local := ctx.Value(batteryModelKey{}).(batteryModel)
	if local && !l.batteryRecordingOnly && os.Getenv("_DAGGER_BATTERY_DIR") == "" {
		// The capturing client's configuration need not be the one that
		// served this conversation. Never guess that a default is live.
		if l.provider == "" && l.model == "" {
			return nil, fmt.Errorf("battery: pin source model and provider before capturing a default route")
		}
		if l.provider == "" && new(LLMRouter).isRecording(l.model) {
			// Only the source's memo can distinguish a recording from a
			// local provider serving a recording-shaped model name. Read
			// its kind, never its endpoint configuration or credentials.
			l.endpointMtx.Lock()
			route := l.endpoint
			l.endpointMtx.Unlock()
			if route == nil || route.Model != l.model {
				return nil, fmt.Errorf("battery: pin source provider before capturing an ambiguous route")
			}
			if _, recording := route.Client.(*RecordedResponseProvider); recording {
				d.Model, d.Effort = l.model, l.reasoningEffort
			} else {
				d.Live = true
			}
		} else {
			d.Live = true
		}
	} else {
		if _, err := batteryRecordingEndpoint(l.model, l.provider, l.reasoningEffort); err != nil {
			return nil, err
		}
		d.Model, d.Effort = l.model, l.reasoningEffort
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
				return nil, fmt.Errorf("battery: lazy tool recipe for %s not portable", b.typeName())
			}
			obj, err = w.srv.Load(ctx, b.id)
			if err != nil {
				return nil, err
			}
		}
		s, err := w.edge(ctx, obj)
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", b.typeName(), err)
		}
		d.Tools = append(d.Tools, batteryTool{s, b.Owner, b.typeName(), b.Except, b.Version})
	}
	for _, sk := range m.skillDirs {
		s, err := w.edge(ctx, sk.Directory)
		if err != nil {
			return nil, err
		}
		d.Skills = append(d.Skills, batterySkill{s, sk.Owner})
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
func (r *BatteryReader) conversation(ctx context.Context, d *batteryConversation) (out dagql.ObjectResult[*LLM], err error) {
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
				return out, fmt.Errorf("battery: no destination model configured")
			}
		}
		route, err := r.router.Route(l.model, l.provider)
		if err != nil {
			return out, fmt.Errorf("battery: destination model: %w", err)
		}
		if route.Model == "" {
			return out, fmt.Errorf("battery: no destination model configured")
		}
		// Keep the selector for aliases/prefixes; a resolved model ID is
		// not another selector (e.g. openai-codex/gpt resolves to gpt).
		l.provider = string(route.Provider)
		if _, recording := route.Client.(*RecordedResponseProvider); recording {
			// Choosing a recording destination opts this restored tip into
			// recording-only mode, just like loading an offline receipt.
			l.model, l.batteryRecordingOnly = route.Model, true
		}
	} else {
		if _, err := batteryRecordingEndpoint(d.Model, d.Provider, d.Effort); err != nil {
			return out, err
		}
		l.model, l.provider, l.reasoningEffort = d.Model, d.Provider, d.Effort
		l.batteryRecordingOnly = true
	}
	l.mcp.ownerAgent = d.Owner
	if !d.Workspace.Empty() {
		v, err := r.valueOfType(ctx, d.Workspace, "Workspace")
		if err != nil {
			return out, err
		}
		ws, ok := v.(dagql.ObjectResult[*Workspace])
		if !ok {
			return out, fmt.Errorf("battery: wrong workspace type")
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
			return out, fmt.Errorf("battery: expected expertise")
		}
		l.Expertise = append(l.Expertise, e)
	}
	for _, t := range d.Tools {
		o, err := r.valueOfType(ctx, t.Value, t.Type)
		if err != nil {
			return out, err
		}
		if t.Type != o.Type().Name() {
			return out, fmt.Errorf("battery: tool type mismatch %q != %q", t.Type, o.Type().Name())
		}
		srv := r.srv
		if m, ok := dagql.UnwrapAs[*ModuleObject](o); ok {
			if m.Module.Self() == nil || m.Module.Self().Deps == nil {
				return out, fmt.Errorf("battery: missing defining module of %s", t.Type)
			}
			srv, err = m.Module.Self().Deps.Append(NewUserMod(m.Module)).Schema(ctx)
			if err != nil {
				return out, err
			}
		}
		class, ok := srv.ObjectType(t.Type)
		if !ok {
			return out, fmt.Errorf("battery: cannot resolve defining class %s", t.Type)
		}
		o, err = class.New(o)
		if err != nil {
			return out, err
		}
		l.mcp = l.mcp.withToolsOwner(o, srv.Schema(), t.Except, t.Owner, t.Version)
	}
	for _, s := range d.Skills {
		o, err := r.valueOfType(ctx, s.Value, "Directory")
		if err != nil {
			return out, err
		}
		dir, ok := o.(dagql.ObjectResult[*Directory])
		if !ok {
			return out, fmt.Errorf("battery: expected skill Directory")
		}
		l.mcp = l.mcp.withSkillsOwner(dir, s.Owner)
	}
	return batteryAttach(ctx, r.srv, l)
}

func (*batteryConversation) snapshotName() string { return "FrozenConversation" }
func (p *batteryConversation) snapshotEdges(visit snapshotEdgeVisitor) error {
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
