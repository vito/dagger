package core

// PROTOTYPE (proto-journal): a conversation written out as data plus
// references to its current state, and opened again as a fresh conversation
// whose dagql result has no receiver chain behind it. Not product code.
//
// What an LLM value carries, and how the checkpoint treats each part:
//
//	Messages                      data (JSON, lossless: blocks, usage, origin, owner)
//	model/provider/effort/flags   data
//	OwnerAgentHandle              data
//	ComposingExpertise            data (always empty at a step boundary)
//	Expertise                     reference (handle)
//	mcp.workspace                 reference (handle, or re-materialized)
//	mcp.boundTools                reference per binding (handle, or re-materialized)
//	                              + except/owner/version as data; definingSchema
//	                              is recomputed on open from the object's recipe
//	mcp.skillDirs                 reference (handle, or re-materialized) + owner
//	mcp.mcpServers                reference (Service handle; session-bound)
//	endpoint memo, mcp scratch    dropped (per-session / per-step by design)
//	mcp.standalone/scopeBase      dropped (only for `dagger mcp`)

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
)

const LLMCheckpointFormat = "proto-journal/v1"

// LLMCheckpoint is a conversation as data plus state references.
type LLMCheckpoint struct {
	Format string `json:"format"`

	Model                      string `json:"model"`
	Provider                   string `json:"provider,omitempty"`
	ReasoningEffort            string `json:"reasoningEffort,omitempty"`
	DisableDefaultSystemPrompt bool   `json:"disableDefaultSystemPrompt,omitempty"`
	MaxSteps                   int    `json:"maxSteps,omitempty"`
	OwnerAgentHandle           string `json:"ownerAgentHandle,omitempty"`

	Messages []*LLMMessage `json:"messages"`

	// Rematerialized reports how the state references were produced: false
	// = the bound results' own handles (they keep their derivation chains),
	// true = handles of copies re-materialized without their derivation chain
	// where the kind allows it (see RematerializeResult).
	Rematerialized bool                     `json:"rematerialized"`
	Workspace      *LLMCheckpointRef        `json:"workspace,omitempty"`
	Tools          []LLMCheckpointTool      `json:"tools,omitempty"`
	Skills         []LLMCheckpointSkill     `json:"skills,omitempty"`
	Expertise      []LLMCheckpointRef       `json:"expertise,omitempty"`
	MCPServers     []LLMCheckpointMCPServer `json:"mcpServers,omitempty"`

	// Notes say, per reference, what could not be re-materialized and why.
	Notes []string `json:"notes,omitempty"`
}

// LLMCheckpointRef is a reference to a live engine result: an encoded handle
// ID. It resolves on any session of the same engine while some owner (a
// session edge, a persisted edge or a dependency edge) keeps the result alive.
type LLMCheckpointRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Mode is "handle" (the original result) or "rematerialized".
	Mode string `json:"mode"`
}

type LLMCheckpointTool struct {
	LLMCheckpointRef
	Except  []string `json:"except,omitempty"`
	Owner   string   `json:"owner,omitempty"`
	Version int      `json:"version,omitempty"`
}

type LLMCheckpointSkill struct {
	LLMCheckpointRef
	Owner string `json:"owner,omitempty"`
}

type LLMCheckpointMCPServer struct {
	Name    string           `json:"name"`
	Service LLMCheckpointRef `json:"service"`
}

func checkpointRef(res dagql.AnyResult, mode string) (*LLMCheckpointRef, error) {
	id, err := res.ID()
	if err != nil {
		return nil, err
	}
	enc, err := id.Encode()
	if err != nil {
		return nil, err
	}
	return &LLMCheckpointRef{Type: res.Type().Name(), ID: enc, Mode: mode}, nil
}

// Checkpoint writes the conversation out as data plus state references. With
// rematerialize, each state reference is first replaced by a copy without its
// derivation chain (see RematerializeResult), attached to the calling session.
func (llm *LLM) Checkpoint(ctx context.Context, srv *dagql.Server, rematerialize bool) (*LLMCheckpoint, error) {
	llm.endpointMtx.Lock()
	cp := &LLMCheckpoint{
		Format:                     LLMCheckpointFormat,
		Model:                      llm.model,
		Provider:                   llm.provider,
		ReasoningEffort:            llm.reasoningEffort,
		DisableDefaultSystemPrompt: llm.disableDefaultSystemPrompt,
		MaxSteps:                   llm.maxSteps,
		OwnerAgentHandle:           llm.OwnerAgentHandle,
		Messages:                   llm.Messages,
		Rematerialized:             rematerialize,
	}
	llm.endpointMtx.Unlock()
	if len(llm.ComposingExpertise) > 0 {
		cp.Notes = append(cp.Notes, "dropped: composingExpertise (checkpoint taken mid-composition)")
	}

	ref := func(what string, res dagql.AnyObjectResult) (*LLMCheckpointRef, error) {
		mode := "handle"
		if rematerialize {
			out, notes, err := RematerializeResult(ctx, srv, res)
			if err != nil {
				return nil, fmt.Errorf("rematerialize %s: %w", what, err)
			}
			for _, n := range notes {
				cp.Notes = append(cp.Notes, what+": "+n)
			}
			if call, err := out.ResultCall(); err == nil && call != nil &&
				call.Kind == dagql.ResultCallKindSynthetic && call.SyntheticOp == rematerializedSyntheticOp {
				mode = "rematerialized"
			}
			res = out
		}
		return checkpointRef(res, mode)
	}

	for i, entry := range llm.Expertise {
		r, err := checkpointRef(entry, "handle")
		if err != nil {
			return nil, fmt.Errorf("expertise %d: %w", i, err)
		}
		cp.Expertise = append(cp.Expertise, *r)
	}
	if len(llm.Expertise) > 0 {
		cp.Notes = append(cp.Notes, "expertise: carried by handle (Expertise values reference module sources)")
	}
	if llm.mcp == nil {
		return cp, nil
	}
	if ws := llm.mcp.workspace; ws.Self() != nil {
		r, err := ref("workspace", ws)
		if err != nil {
			return nil, err
		}
		cp.Workspace = r
	}
	for _, b := range llm.mcp.boundTools {
		obj, _, err := llm.mcp.boundToolObject(ctx, srv, b.typeName())
		if err != nil {
			return nil, fmt.Errorf("bound tool %s: %w", b.typeName(), err)
		}
		if obj == nil {
			return nil, fmt.Errorf("bound tool %s: no object", b.typeName())
		}
		r, err := ref("tool "+b.typeName(), obj)
		if err != nil {
			return nil, err
		}
		cp.Tools = append(cp.Tools, LLMCheckpointTool{LLMCheckpointRef: *r, Except: b.Except, Owner: b.Owner, Version: b.Version})
	}
	for _, s := range llm.mcp.skillDirs {
		if s.unavailable {
			return nil, fmt.Errorf("cannot represent unavailable skill directory in %s", LLMCheckpointFormat)
		}
		r, err := ref("skills", s.Directory)
		if err != nil {
			return nil, err
		}
		cp.Skills = append(cp.Skills, LLMCheckpointSkill{LLMCheckpointRef: *r, Owner: s.Owner})
	}
	for name, server := range llm.mcp.mcpServers {
		r, err := checkpointRef(server.Service, "handle")
		if err != nil {
			return nil, fmt.Errorf("mcp server %s: %w", name, err)
		}
		cp.MCPServers = append(cp.MCPServers, LLMCheckpointMCPServer{Name: name, Service: *r})
		cp.Notes = append(cp.Notes, "mcp server "+name+": carried by handle (a Service: its live MCP session is per Dagger session and is re-dialed)")
	}
	return cp, nil
}

func loadCheckpointRef(ctx context.Context, srv *dagql.Server, ref LLMCheckpointRef) (dagql.AnyObjectResult, error) {
	var id call.ID
	if err := id.Decode(ref.ID); err != nil {
		return nil, fmt.Errorf("decode %s ref: %w", ref.Type, err)
	}
	obj, err := srv.Load(ctx, &id)
	if err != nil {
		return nil, fmt.Errorf("load %s ref: %w", ref.Type, err)
	}
	return obj, nil
}

// LLMFromCheckpoint opens a checkpoint as a fresh conversation value. The
// value's dependencies are exactly what it declares (AttachDependencyResults:
// workspace, bound objects and their modules, skill directories, expertise);
// nothing references the conversation it was written from.
func LLMFromCheckpoint(ctx context.Context, srv *dagql.Server, cp *LLMCheckpoint) (*LLM, error) {
	if cp.Format != LLMCheckpointFormat {
		return nil, fmt.Errorf("unsupported checkpoint format %q", cp.Format)
	}
	llm := &LLM{
		model:                      cp.Model,
		provider:                   cp.Provider,
		reasoningEffort:            cp.ReasoningEffort,
		disableDefaultSystemPrompt: cp.DisableDefaultSystemPrompt,
		maxSteps:                   cp.MaxSteps,
		OwnerAgentHandle:           cp.OwnerAgentHandle,
		Messages:                   cp.Messages,
		mcp:                        newMCP(),
		endpointMtx:                &sync.Mutex{},
	}
	llm.mcp.ownerAgent = cp.OwnerAgentHandle
	for _, r := range cp.Expertise {
		obj, err := loadCheckpointRef(ctx, srv, r)
		if err != nil {
			return nil, err
		}
		entry, ok := obj.(dagql.ObjectResult[*Expertise])
		if !ok {
			return nil, fmt.Errorf("expertise ref: unexpected %T", obj)
		}
		llm.Expertise = append(llm.Expertise, entry)
	}
	if cp.Workspace != nil {
		obj, err := loadCheckpointRef(ctx, srv, *cp.Workspace)
		if err != nil {
			return nil, err
		}
		ws, ok := obj.(dagql.ObjectResult[*Workspace])
		if !ok {
			return nil, fmt.Errorf("workspace ref: unexpected %T", obj)
		}
		llm.mcp.workspace = ws
	}
	for _, t := range cp.Tools {
		obj, err := loadCheckpointRef(ctx, srv, t.LLMCheckpointRef)
		if err != nil {
			return nil, err
		}
		// As LLM.withTools' eager path: the binding captures the schema that
		// defines the object's type, found from its recipe's provenance.
		recipeID, err := obj.RecipeID(ctx)
		if err != nil {
			return nil, fmt.Errorf("tool %s recipe: %w", t.Type, err)
		}
		objType, definingServer, ok, err := srv.ObjectTypeAndServerForID(ctx, recipeID)
		if err != nil {
			return nil, fmt.Errorf("tool %s defining server: %w", t.Type, err)
		}
		if !ok {
			return nil, fmt.Errorf("tool %s: cannot resolve defining schema", t.Type)
		}
		obj, err = objType.New(obj)
		if err != nil {
			return nil, fmt.Errorf("tool %s class: %w", t.Type, err)
		}
		llm.mcp = llm.mcp.withToolsOwner(obj, definingServer.Schema(), t.Except, t.Owner, t.Version)
	}
	for _, s := range cp.Skills {
		obj, err := loadCheckpointRef(ctx, srv, s.LLMCheckpointRef)
		if err != nil {
			return nil, err
		}
		dir, ok := obj.(dagql.ObjectResult[*Directory])
		if !ok {
			return nil, fmt.Errorf("skills ref: unexpected %T", obj)
		}
		llm.mcp = llm.mcp.withSkillsOwner(dir, s.Owner)
	}
	for _, m := range cp.MCPServers {
		obj, err := loadCheckpointRef(ctx, srv, m.Service)
		if err != nil {
			return nil, err
		}
		svc, ok := obj.(dagql.ObjectResult[*Service])
		if !ok {
			return nil, fmt.Errorf("mcp server %s: unexpected %T", m.Name, obj)
		}
		llm.mcp = llm.mcp.WithMCPServer(&MCPServerConfig{Name: m.Name, Service: svc})
	}
	return llm, nil
}

// EncodeLLMCheckpoint / DecodeLLMCheckpoint are the wire form (JSON).
func EncodeLLMCheckpoint(cp *LLMCheckpoint) (string, error) {
	b, err := json.Marshal(cp)
	return string(b), err
}

func DecodeLLMCheckpoint(s string) (*LLMCheckpoint, error) {
	var cp LLMCheckpoint
	if err := json.Unmarshal([]byte(s), &cp); err != nil {
		return nil, err
	}
	return &cp, nil
}
