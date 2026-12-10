package core

// PROTOTYPE (proto-journal): re-materialize a state value without its
// derivation chain. The copy holds the same content (the same snapshots,
// reopened by snapshot ID) under a synthetic call frame that names no
// receiver and no ID argument, so its only dependencies are the ones its
// value declares. Not product code.

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
	"github.com/dagger/dagger/engine"
)

const rematerializedSyntheticOp = "protoRematerialized"

// RematerializeResult returns a copy of res without its derivation chain, and
// notes on what it could not cut. Kinds it does not know are returned as-is
// (by handle), with a note.
func RematerializeResult(ctx context.Context, srv *dagql.Server, res dagql.AnyObjectResult) (dagql.AnyObjectResult, []string, error) {
	r := &rematerializer{srv: srv, done: map[string]dagql.AnyObjectResult{}}
	out, err := r.result(ctx, res)
	return out, r.notes, err
}

type rematerializer struct {
	srv   *dagql.Server
	notes []string
	done  map[string]dagql.AnyObjectResult
}

func (r *rematerializer) note(format string, args ...any) {
	n := fmt.Sprintf(format, args...)
	if !slices.Contains(r.notes, n) {
		r.notes = append(r.notes, n)
	}
}

func (r *rematerializer) result(ctx context.Context, res dagql.AnyObjectResult) (dagql.AnyObjectResult, error) {
	if res == nil || res.Unwrap() == nil {
		return res, nil
	}
	key := ""
	if id, err := res.ID(); err == nil {
		key, _ = id.Encode()
	}
	if out, ok := r.done[key]; ok && key != "" {
		return out, nil
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return nil, err
	}
	var value dagql.Typed
	switch v := res.Unwrap().(type) {
	case *Directory:
		if err := cache.Evaluate(ctx, res); err != nil {
			return nil, fmt.Errorf("evaluate directory: %w", err)
		}
		value, err = cloneDetachedDirectoryForContainerResult(ctx, v)
	case *File:
		if err := cache.Evaluate(ctx, res); err != nil {
			return nil, fmt.Errorf("evaluate file: %w", err)
		}
		value, err = cloneDetachedFileForContainerResult(ctx, v)
	case *Changeset:
		value, err = r.changeset(ctx, v)
	case *Workspace:
		value, err = r.workspace(ctx, v)
	case *Container:
		if err := cache.Evaluate(ctx, res); err != nil {
			return nil, fmt.Errorf("evaluate container: %w", err)
		}
		value, err = r.container(ctx, v)
	case *ModuleObject:
		value, err = r.moduleObject(ctx, v)
	default:
		r.note("%s: kept by handle (no re-materialization for this kind; it keeps its derivation chain)", res.Type().Name())
		return res, nil
	}
	if err != nil {
		return nil, err
	}
	out, err := attachRematerialized(ctx, r.srv, res, value)
	if err != nil {
		return nil, err
	}
	if key != "" {
		r.done[key] = out
	}
	return out, nil
}

// attachRematerialized gives value a result of its own: a synthetic frame
// whose only argument is the source's handle (as a string literal, so it is
// not a dependency), keeping the source frame's module provenance so the
// object's defining schema still resolves.
func attachRematerialized(ctx context.Context, srv *dagql.Server, src dagql.AnyObjectResult, value dagql.Typed) (dagql.AnyObjectResult, error) {
	srcID, err := src.ID()
	if err != nil {
		return nil, err
	}
	of, err := srcID.Encode()
	if err != nil {
		return nil, err
	}
	frame := &dagql.ResultCall{
		Kind:        dagql.ResultCallKindSynthetic,
		SyntheticOp: rematerializedSyntheticOp,
		Type:        dagql.NewResultCallType(value.Type()),
		Args: []*dagql.ResultCallArg{{
			Name:  "of",
			Value: &dagql.ResultCallLiteral{Kind: dagql.ResultCallLiteralKindString, StringValue: of},
		}},
	}
	if srcCall, err := src.ResultCall(); err == nil && srcCall != nil {
		frame.Module = srcCall.Module
	}
	inst, err := dagql.NewResultForCall[dagql.Typed](value, frame)
	if err != nil {
		return nil, err
	}
	obj, err := src.ObjectType().New(inst)
	if err != nil {
		return nil, err
	}
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return nil, err
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return nil, err
	}
	attached, err := cache.AttachResult(ctx, md.SessionID, srv, obj)
	if err != nil {
		return nil, fmt.Errorf("attach rematerialized %s: %w", value.Type().Name(), err)
	}
	typed, ok := attached.(dagql.AnyObjectResult)
	if !ok {
		return nil, fmt.Errorf("attach rematerialized %s: unexpected %T", value.Type().Name(), attached)
	}
	return typed, nil
}

func (r *rematerializer) dir(ctx context.Context, d dagql.ObjectResult[*Directory]) (dagql.ObjectResult[*Directory], error) {
	if d.Self() == nil {
		return d, nil
	}
	out, err := r.result(ctx, d)
	if err != nil {
		return d, err
	}
	typed, ok := out.(dagql.ObjectResult[*Directory])
	if !ok {
		return d, fmt.Errorf("rematerialized directory: unexpected %T", out)
	}
	return typed, nil
}

func (r *rematerializer) changeset(ctx context.Context, ch *Changeset) (*Changeset, error) {
	before, err := r.dir(ctx, ch.Before)
	if err != nil {
		return nil, fmt.Errorf("changeset before: %w", err)
	}
	after, err := r.dir(ctx, ch.After)
	if err != nil {
		return nil, fmt.Errorf("changeset after: %w", err)
	}
	return NewChangeset(ctx, before, after)
}

func (r *rematerializer) workspace(ctx context.Context, ws *Workspace) (*Workspace, error) {
	cp := ws.Clone()
	var err error
	if cp.rootfs, err = r.dir(ctx, ws.rootfs); err != nil {
		return nil, fmt.Errorf("workspace rootfs: %w", err)
	}
	if cp.mounts, err = r.dir(ctx, ws.mounts); err != nil {
		return nil, fmt.Errorf("workspace mounts: %w", err)
	}
	if cp.source, err = r.workspaceSource(ctx, ws.source); err != nil {
		return nil, err
	}
	if ws.ClientID != "" {
		r.note("Workspace: live (ClientID set): host reads still route through the owning client, which must stay connected")
	}
	return cp, nil
}

func (r *rematerializer) workspaceSource(ctx context.Context, src WorkspaceSource) (WorkspaceSource, error) {
	switch src := src.(type) {
	case nil:
		return nil, nil
	case *WorkspaceSourceClientLocal, *WorkspaceSourceRootlessLocal:
		r.note("Workspace: host-backed base kept as-is (no engine-side content to re-materialize)")
		return src, nil
	case *WorkspaceSourceDirectory:
		root, err := r.dir(ctx, src.Root)
		if err != nil {
			return nil, fmt.Errorf("workspace directory source: %w", err)
		}
		return &WorkspaceSourceDirectory{Root: root}, nil
	case *WorkspaceSourceGitRef:
		r.note("Workspace: git base kept by handle (git(url).ref: constant, not history)")
		return src, nil
	case *WorkspaceSourceOverlay:
		base, err := r.workspaceSource(ctx, src.Base)
		if err != nil {
			return nil, err
		}
		out := &WorkspaceSourceOverlay{
			Base:         base,
			TouchedPaths: slices.Clone(src.TouchedPaths),
			SeededPaths:  slices.Clone(src.SeededPaths),
			Changes:      src.Changes,
		}
		if src.Changes.Self() != nil {
			changes, err := r.result(ctx, src.Changes)
			if err != nil {
				return nil, fmt.Errorf("workspace overlay changes: %w", err)
			}
			typed, ok := changes.(dagql.ObjectResult[*Changeset])
			if !ok {
				return nil, fmt.Errorf("workspace overlay changes: unexpected %T", changes)
			}
			out.Changes = typed
		}
		return out, nil
	default:
		return nil, fmt.Errorf("workspace source %T: unsupported", src)
	}
}

func (r *rematerializer) container(ctx context.Context, src *Container) (*Container, error) {
	if src.FS == nil {
		return nil, fmt.Errorf("container: no rootfs accessor")
	}
	rootfs, ok := src.FS.Peek()
	if !ok {
		return nil, fmt.Errorf("container: rootfs not materialized")
	}
	cp := NewContainer(src.Platform)
	cp.fromContentDigestSafe = false
	if rootfs != nil {
		detached, err := cloneDetachedDirectoryForContainerResult(ctx, rootfs)
		if err != nil {
			return nil, fmt.Errorf("container rootfs: %w", err)
		}
		cp.FS.setValue(detached)
	}
	meta, err := CloneContainerMetaSnapshot(ctx, src.MetaSnapshot)
	if err != nil {
		return nil, fmt.Errorf("container meta: %w", err)
	}
	if meta != nil {
		cp.MetaSnapshot = meta
	}
	cp.Config = src.Config
	cp.Config.Env = slices.Clone(src.Config.Env)
	cp.EnabledGPUs = slices.Clone(src.EnabledGPUs)
	cp.Annotations = slices.Clone(src.Annotations)
	cp.VolatileEnv = slices.Clone(src.VolatileEnv)
	cp.ImageRef = src.ImageRef
	cp.Ports = slices.Clone(src.Ports)
	cp.DefaultTerminalCmd = src.DefaultTerminalCmd
	cp.SystemEnvNames = slices.Clone(src.SystemEnvNames)
	cp.DefaultArgs = src.DefaultArgs
	// Session-bound or engine-global references: carried as they are.
	cp.Secrets = slices.Clone(src.Secrets)
	cp.Sockets = slices.Clone(src.Sockets)
	cp.Services = slices.Clone(src.Services)
	if len(src.Secrets) > 0 {
		r.note("Container: secrets carried by handle (session resources: the opening session must hold them)")
	}
	if len(src.Sockets) > 0 {
		r.note("Container: sockets carried by handle (session resources: host-bound, not portable)")
	}
	if len(src.Services) > 0 {
		r.note("Container: service bindings carried by handle (a running service is per session)")
	}
	for _, mnt := range src.Mounts {
		m := mnt
		switch {
		case mnt.DirectorySource != nil:
			d, ok := mnt.DirectorySource.Peek()
			if !ok {
				return nil, fmt.Errorf("container mount %s: not materialized", mnt.Target)
			}
			detached, err := cloneDetachedDirectoryForContainerResult(ctx, d)
			if err != nil {
				return nil, fmt.Errorf("container mount %s: %w", mnt.Target, err)
			}
			m.DirectorySource = new(LazyAccessor[*Directory, *Container])
			m.DirectorySource.setValue(detached)
		case mnt.FileSource != nil:
			f, ok := mnt.FileSource.Peek()
			if !ok {
				return nil, fmt.Errorf("container mount %s: not materialized", mnt.Target)
			}
			detached, err := cloneDetachedFileForContainerResult(ctx, f)
			if err != nil {
				return nil, fmt.Errorf("container mount %s: %w", mnt.Target, err)
			}
			m.FileSource = new(LazyAccessor[*File, *Container])
			m.FileSource.setValue(detached)
		case mnt.CacheSource != nil:
			r.note("Container: cache volume mounts kept by handle (cacheVolume(key): constant)")
		case mnt.VolumeSource != nil:
			r.note("Container: volume mounts kept by handle")
		case mnt.FilesSource != nil:
			r.note("Container: files mounts kept by handle (each file keeps its chain)")
		}
		cp.Mounts = append(cp.Mounts, m)
	}
	return cp, nil
}

func (r *rematerializer) moduleObject(ctx context.Context, src *ModuleObject) (*ModuleObject, error) {
	fields := make(map[string]any, len(src.Fields))
	for _, name := range slices.Sorted(maps.Keys(src.Fields)) {
		v, err := r.fieldValue(ctx, src.Fields[name])
		if err != nil {
			return nil, fmt.Errorf("module object field %q: %w", name, err)
		}
		fields[name] = v
	}
	if src.CollectionBase != nil {
		r.note("module object: collection base dropped")
	}
	r.note("module object: module (and its source/runtime) kept by handle: constant per module revision, not history")
	return &ModuleObject{
		Module:       src.Module,
		TypeDef:      src.TypeDef,
		Fields:       fields,
		ArtifactView: src.ArtifactView,
	}, nil
}

func (r *rematerializer) fieldValue(ctx context.Context, v any) (any, error) {
	switch x := v.(type) {
	case dagql.AnyObjectResult:
		return r.result(ctx, x)
	case string:
		var id call.ID
		if err := id.Decode(x); err != nil {
			return x, nil
		}
		obj, err := r.srv.Load(ctx, &id)
		if err != nil {
			return nil, fmt.Errorf("load field ID: %w", err)
		}
		return r.result(ctx, obj)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			o, err := r.fieldValue(ctx, item)
			if err != nil {
				return nil, err
			}
			out[i] = o
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			o, err := r.fieldValue(ctx, item)
			if err != nil {
				return nil, err
			}
			out[k] = o
		}
		return out, nil
	default:
		return v, nil
	}
}
