package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/opencontainers/go-digest"
)

type batteryImage struct {
	Version int                    `json:"version"`
	Agents  json.RawMessage        `json:"agents"`
	Slots   map[string]batterySlot `json:"slots"`
}

// Both the environment switch and main-client check are required. This
// private local battery is one trust domain, not a shared engine API.
func batteryStore(ctx context.Context, q *Query) (*agentcheckpoint.Store, error) {
	if err := q.RequireMainClient(ctx); err != nil {
		return nil, err
	}
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if md.InertAttachables {
		return nil, fmt.Errorf("battery: inert client")
	}
	p := os.Getenv("_DAGGER_BATTERY_DIR")
	if !filepath.IsAbs(p) || p == "/" {
		return nil, fmt.Errorf("battery: disabled; isolated engine volume required")
	}
	return agentcheckpoint.Open(filepath.Join(p, "checkpoints"))
}

func SaveBattery(ctx context.Context, q *Query, name string) (string, error) {
	store, err := batteryStore(ctx, q)
	if err != nil {
		return "", err
	}
	prev, _, err := store.Load(ctx, name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	srv, err := CurrentDagqlServer(ctx)
	if err != nil {
		return "", err
	}
	w := &BatteryWriter{srv: srv, store: store, required: map[digest.Digest]bool{}}
	img := batteryImage{Version: 1, Slots: map[string]batterySlot{}}
	seen := map[uint64]string{}
	visiting := map[uint64]bool{}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return "", err
	}
	w.put = func(ctx context.Context, o dagql.AnyObjectResult) (string, error) {
		if o == nil {
			return "", fmt.Errorf("battery: missing object")
		}
		id, err := o.ID()
		if err != nil {
			return "", err
		}
		key := id.EngineResultID()
		if s := seen[key]; s != "" {
			return s, nil
		}
		if visiting[key] {
			return "", fmt.Errorf("battery: cycle at %s", o.Type().Name())
		}
		visiting[key] = true
		defer delete(visiting, key)
		reqs, err := cache.BatteryRequirements(ctx, o)
		if err != nil {
			return "", err
		}
		var peers []string
		for _, req := range reqs {
			p := strings.SplitN(string(req), ":", 3)
			if len(p) != 3 || p[0] != "agent-reference" || p[2] == "" {
				return "", fmt.Errorf("battery: %s needs nonportable session resources", o.Type().Name())
			}
			ars, err := q.Agents(ctx)
			if err != nil {
				return "", err
			}
			ars.mu.Lock()
			known := ars.incarnation == p[1] && ars.entries[p[2]] != nil
			ars.mu.Unlock()
			if !known {
				return "", fmt.Errorf("battery: foreign agent resource on %s", o.Type().Name())
			}
			peers = append(peers, p[2])
		}
		var kind string
		var raw json.RawMessage
		switch v := o.(type) {
		case dagql.ObjectResult[*LLM]:
			kind = "LLM"
			raw, err = w.conversation(ctx, v)
		case dagql.ObjectResult[*Expertise]:
			kind = "Expertise"
			raw, err = w.expertise(ctx, v)
		case dagql.ObjectResult[*Workspace]:
			kind = "Workspace"
			raw, err = w.workspace(ctx, v)
		case dagql.ObjectResult[*GitRef]:
			kind = "GitRef"
			raw, err = w.gitRef(ctx, v)
		case dagql.ObjectResult[*Directory], dagql.ObjectResult[*File]:
			kind = o.Type().Name()
			raw, err = w.filesystem(ctx, o)
		case dagql.ObjectResult[*Changeset]:
			kind = "Changeset"
			b, e := w.put(ctx, v.Self().Before)
			if e != nil {
				return "", e
			}
			a, e := w.put(ctx, v.Self().After)
			if e != nil {
				return "", e
			}
			raw, err = json.Marshal([2]string{b, a})
		default:
			if _, ok := dagql.UnwrapAs[*ModuleObject](o); !ok {
				return "", fmt.Errorf("battery: unsupported root %s", o.Type().Name())
			}
			kind = "ModuleObject"
			raw, err = w.moduleObject(ctx, o)
		}
		if err != nil {
			return "", fmt.Errorf("capture %s: %w", kind, err)
		}
		slot := fmt.Sprintf("s%d", len(img.Slots))
		img.Slots[slot] = batterySlot{Kind: kind, Data: raw, PeerRequirements: peers}
		seen[key] = slot
		return slot, nil
	}
	img.Agents, err = CaptureBatteryAgents(ctx, func(o dagql.ObjectResult[*LLM]) (string, error) { return w.put(ctx, o) })
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(img)
	if err != nil {
		return "", err
	}
	revision, err := store.Commit(ctx, name, prev, data, slices.Sorted(maps.Keys(w.required)))
	return revision.String(), err
}

func LoadBattery(ctx context.Context, q *Query, name string) (string, error) {
	store, err := batteryStore(ctx, q)
	if err != nil {
		return "", err
	}
	rev, data, err := store.Load(ctx, name)
	if err != nil {
		return "", err
	}
	var img batteryImage
	if err = json.Unmarshal(data, &img); err != nil {
		return "", err
	}
	if img.Version != 1 {
		return "", fmt.Errorf("battery: unknown manifest version %d", img.Version)
	}
	srv, err := CurrentDagqlServer(ctx)
	if err != nil {
		return "", err
	}
	r := &BatteryReader{srv: srv, store: store}
	done := map[string]dagql.AnyObjectResult{}
	visiting := map[string]bool{}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return "", err
	}
	r.get = func(ctx context.Context, slot string) (dagql.AnyObjectResult, error) {
		if out := done[slot]; out != nil {
			return out, nil
		}
		v, ok := img.Slots[slot]
		if !ok || visiting[slot] {
			return nil, fmt.Errorf("battery: missing or cyclic slot %q", slot)
		}
		visiting[slot] = true
		defer delete(visiting, slot)
		var out dagql.AnyObjectResult
		var err error
		switch v.Kind {
		case "LLM":
			out, err = r.conversation(ctx, v.Data)
		case "Expertise":
			out, err = r.expertise(ctx, v.Data)
		case "Workspace":
			out, err = r.workspace(ctx, v.Data)
		case "GitRef":
			out, err = r.gitRef(ctx, v.Data)
		case "File", "Directory":
			out, err = r.filesystem(ctx, v.Kind, v.Data)
		case "ModuleObject":
			out, err = r.moduleObject(ctx, v.Data)
		case "Changeset":
			var s []string
			if err = json.Unmarshal(v.Data, &s); err != nil || len(s) != 2 {
				return nil, fmt.Errorf("battery: malformed changeset")
			}
			ds := [2]dagql.ObjectResult[*Directory]{}
			for i, k := range s {
				o, e := r.get(ctx, k)
				if e != nil {
					return nil, e
				}
				var ok bool
				ds[i], ok = o.(dagql.ObjectResult[*Directory])
				if !ok {
					return nil, fmt.Errorf("battery: changeset needs Directory")
				}
			}
			c, e := NewChangeset(ctx, ds[0], ds[1])
			if e != nil {
				return nil, e
			}
			out, err = batteryAttach(ctx, srv, c)
		default:
			return nil, fmt.Errorf("battery: unknown slot kind %q", v.Kind)
		}
		if err != nil {
			return nil, fmt.Errorf("restore %s %s: %w", slot, v.Kind, err)
		}
		for _, h := range v.PeerRequirements {
			id, err := BatteryAgentID(ctx, h)
			if err != nil {
				return nil, err
			}
			peer, err := srv.Load(ctx, id)
			if err != nil {
				return nil, err
			}
			if err = cache.AddExplicitDependency(ctx, out, peer, "battery restored capability"); err != nil {
				return nil, err
			}
		}
		done[slot] = out
		return out, nil
	}
	err = RestoreBatteryAgents(ctx, img.Agents, func(ctx context.Context, key string) (out dagql.ObjectResult[*LLM], err error) {
		v, e := r.get(ctx, key)
		if e != nil {
			return out, e
		}
		out, ok := v.(dagql.ObjectResult[*LLM])
		if !ok {
			return out, fmt.Errorf("battery: conversation slot has type %s", v.Type().Name())
		}
		return out, nil
	})
	return rev.String(), err
}
