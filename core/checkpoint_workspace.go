package core

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/contenthash"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// There is exactly one base edge. Changes is the workspace's overlay, not
// the contents of the base: its additions, edits and tombstones must still
// be pending after reopening, and after a disjoint cherry-pick.
type checkpointWorkspace struct {
	Opening   *checkpointCheckoutMatch `json:"opening,omitempty"` // local-only, never a locator
	Delta     *openingCheckoutDelta    `json:"delta,omitempty"`   // pending edits against Opening only
	Git       snapshotEdge             `json:"git,omitzero"`
	Directory snapshotEdge             `json:"directory,omitzero"`
	Changes   snapshotEdge             `json:"changes,omitzero"` // directory bases and legacy Git receipts

	// Image holds the selected Git working tree, not its checkout ancestry.
	// Overlay distinguishes a pending Changeset from a pristine workspace,
	// even when no file changed. Git still names the exact pinned history.
	Image   *oci.Descriptor      `json:"image,omitempty"`
	Overlay bool                 `json:"overlay,omitempty"`
	Views   []workspaceImageView `json:"views,omitempty"` // selected directory metadata outside the image rootfs

	Cwd           string              `json:"cwd"`
	ConfigFile    string              `json:"configFile,omitempty"`
	LockFile      string              `json:"lockFile,omitempty"`
	SelectedEnv   string              `json:"selectedEnv,omitempty"`
	ModuleClients map[string][]string `json:"moduleClients,omitempty"`
}

func (*checkpointWorkspace) snapshotName() string { return "FrozenWorkspace" }

func (p *checkpointWorkspace) checkBacking() error {
	if p.Opening != nil {
		if !p.Git.Empty() || !p.Directory.Empty() || !p.Changes.Empty() || p.Overlay || p.Image != nil || len(p.Views) != 0 || p.Cwd != "" || p.ConfigFile != "" || p.LockFile != "" || p.SelectedEnv != "" || len(p.ModuleClients) != 0 {
			return errors.New("opening checkout cannot carry replacement state")
		}
		if p.Delta != nil {
			if err := checkFilesystemDescriptor(p.Delta.Layer, oci.MediaTypeImageLayer); err != nil {
				return err
			}
		}
		return p.Opening.validate()
	}
	if p.Delta != nil {
		return errors.New("checkpoint delta requires an opening checkout")
	}
	if p.Git.Empty() == p.Directory.Empty() {
		return fmt.Errorf("checkpoint workspace requires exactly one base")
	}
	if p.Image != nil && (p.Git.Empty() || !p.Changes.Empty()) || p.Overlay && p.Image == nil {
		return fmt.Errorf("inconsistent checkpoint workspace image and base")
	}
	if len(p.Views) != 0 {
		if p.Image == nil || (len(p.Views) != 1 && !p.Overlay) || (len(p.Views) != 2 && p.Overlay) {
			return errors.New("invalid workspace image views")
		}
		for _, v := range p.Views {
			if err := v.validate(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *checkpointWorkspace) snapshotImages(visit func(oci.Descriptor, bool) error) error {
	if err := p.checkBacking(); err != nil {
		return err
	}
	if p.Image != nil {
		return visit(*p.Image, p.Overlay)
	}
	return nil
}

func (p *checkpointWorkspace) snapshotEdges(visit snapshotEdgeVisitor) error {
	if err := p.checkBacking(); err != nil {
		return err
	}
	for _, slot := range []struct {
		edge *snapshotEdge
		want string
	}{{&p.Git, "GitRef"}, {&p.Directory, "Directory"}, {&p.Changes, "Changeset"}} {
		if !slot.edge.Empty() {
			if err := visit(slot.edge, slot.want); err != nil {
				return err
			}
		}
	}
	return nil
}

// Freeze and thaw each cross an ownership boundary. Neither the source nor
// the reopened workspace may mutate a frozen module-client list.
func cloneSnapshotModuleClients(clients map[string][]string) map[string][]string {
	if clients == nil {
		return nil
	}
	out := make(map[string][]string, len(clients))
	for scope, targets := range clients {
		out[scope] = slices.Clone(targets)
	}
	return out
}

func (p checkpointWorkspace) validatePaths() error {
	check := func(p string) error {
		if p != "" && (!fs.ValidPath(p) || strings.ContainsAny(p, "\\\x00")) {
			return fmt.Errorf("invalid checkpoint workspace path %q", p)
		}
		return nil
	}
	for _, path := range []string{p.Cwd, p.ConfigFile, p.LockFile} {
		if err := check(path); err != nil {
			return err
		}
	}
	for scope, clients := range p.ModuleClients {
		if err := check(scope); err != nil {
			return err
		}
		for _, client := range clients {
			if err := check(client); err != nil {
				return err
			}
		}
	}
	return nil
}

// A raw retained checkout is not an alternative serialization for a GitRef:
// it includes unrelated refs, private objects, Git config and push routes.
// Walk without following symlinks; apply this to both sides of an overlay,
// since a deleted .git directory would still be present in Before.
func checkCheckpointWorkspaceDir(ctx context.Context, dir dagql.ObjectResult[*Directory]) error {
	if dir.Self() == nil || dir.Self().Snapshot == nil || len(dir.Self().Services) != 0 {
		return fmt.Errorf("missing or service-bound workspace content")
	}
	if dir.Self().HasPendingLazyComputation() {
		return fmt.Errorf("checkpoint: workspace directory is pending; sync before saving")
	}
	err := dir.Self().Mount(ctx, dir, checkCheckpointWorkspaceTree)
	if errors.Is(err, errEmptyResultRef) {
		return nil // scratch
	}
	return err
}

func checkCheckpointWorkspaceChanges(ctx context.Context, ch dagql.ObjectResult[*Changeset]) error {
	if err := checkCheckpointWorkspaceDir(ctx, ch.Self().Before); err != nil {
		return err
	}
	return checkCheckpointWorkspaceDir(ctx, ch.Self().After)
}

func checkCheckpointWorkspaceTree(root string) error {
	return checkWorkspaceGitMetadata(root, nil)
}

func checkWorkspaceGitMetadata(root string, acceptMarker func(string) bool) error {
	return filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.EqualFold(e.Name(), ".git") {
			if e.Type().IsRegular() && acceptMarker != nil && acceptMarker(p) {
				return nil
			}
			return fmt.Errorf("raw Git metadata in checkpoint workspace; use a GitRef base")
		}
		if e.Name() == "HEAD" {
			_, err := os.Lstat(filepath.Join(filepath.Dir(p), "objects"))
			if err == nil {
				return fmt.Errorf("bare Git storage in checkpoint workspace; use a GitRef base")
			}
			if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	})
}

func (w *CheckpointSnapshotWriter) workspace(ctx context.Context, obj dagql.ObjectResult[*Workspace]) (dagql.AnyObjectResult, error) {
	ws := obj.Self()
	if !ws.IsValueWorkspace() || ws.HostPath() != "" {
		return nil, fmt.Errorf("checkpoint requires a frozen value workspace, not a host route")
	}
	if ws.ClientID != "" || ws.mounts.Self() != nil || len(ws.mountPoints) != 0 || ws.compatWorkspace != nil || len(ws.clientModules) != 0 {
		return nil, fmt.Errorf("checkpoint does not support client routes, mounted content, compat workspaces or client modules")
	}
	// The files own project settings and the selected environment. A verified
	// constructor Secret has its own symbolic slot; never store its provider
	// address. Refuse other private overrides rather than dropping them or
	// serializing arbitrary user settings from outside the project.
	if u := ws.UserConfigOverlay(); u != nil {
		if len(u.Env) != 0 {
			return nil, errors.New("checkpoint: unsupported private workspace environment override")
		}
		for name, m := range u.Modules {
			if m.Source != "" || m.Pin != "" {
				return nil, fmt.Errorf("checkpoint: unsupported private module source override for %q", name)
			}
			for key := range m.Settings {
				slot := w.installed.credentialSettings[name]
				if slot == "" || !strings.EqualFold(key, slot) {
					return nil, fmt.Errorf("checkpoint: unsupported private module settings for %q", name)
				}
			}
		}
	}
	p := checkpointWorkspace{Cwd: ws.Cwd, ConfigFile: ws.ConfigFile, LockFile: ws.LockFile, SelectedEnv: ws.selectedEnv, ModuleClients: cloneSnapshotModuleClients(ws.moduleClients)}
	if err := p.validatePaths(); err != nil {
		return nil, err
	}
	var err error
	overlay, hasOverlay := ws.Source().(*WorkspaceSourceOverlay)
	if hasOverlay && (len(overlay.TouchedPaths) != 0 || len(overlay.SeededPaths) != 0 || overlay.Changes.Self() == nil) {
		return nil, fmt.Errorf("incomplete or host-backed checkpoint workspace overlay")
	}
	switch base := ws.BaseSource().(type) {
	case *WorkspaceSourceGitRef:
		// The source stores a Result, but the projection needs its class.
		id, err := base.Ref.ID()
		if err != nil {
			return nil, err
		}
		ref, err := dagql.NewID[*GitRef](id).Load(ctx, w.srv)
		if err != nil {
			return nil, err
		}
		p.Git, err = w.edge(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("checkpoint workspace Git base: %w", err)
		}
		pinned, err := pinnedWorkspaceTree(ctx, w.srv, ref)
		if err != nil {
			return nil, err
		}
		image, err := w.gitWorkspaceImage(ctx, pinned, ws.rootfs, overlay, &p.Views)
		if err != nil {
			return nil, fmt.Errorf("checkpoint workspace image: %w", err)
		}
		p.Image, p.Overlay = &image, hasOverlay
	case *WorkspaceSourceDirectory:
		if err := checkCheckpointWorkspaceDir(ctx, base.Root); err != nil {
			return nil, err
		}
		p.Directory, err = w.edge(ctx, base.Root)
		if err != nil {
			return nil, fmt.Errorf("checkpoint workspace directory: %w", err)
		}
	default:
		return nil, fmt.Errorf("unsupported checkpoint workspace base %T", base)
	}
	if hasOverlay && p.Image == nil {
		if err := checkCheckpointWorkspaceChanges(ctx, overlay.Changes); err != nil {
			return nil, err
		}
		p.Changes, err = w.edge(ctx, overlay.Changes)
		if err != nil {
			return nil, fmt.Errorf("checkpoint workspace changes: %w", err)
		}
	}
	return freezePayload(ctx, w, &p)
}

func (r *CheckpointSnapshotReader) workspace(ctx context.Context, p *checkpointWorkspace) (out dagql.ObjectResult[*Workspace], _ error) {
	if err := p.validatePaths(); err != nil {
		return out, err
	}
	if err := p.checkBacking(); err != nil {
		return out, err
	}
	if p.Opening != nil {
		opening, err := r.opening.resolve(ctx, r.srv, *p.Opening)
		if err != nil {
			return out, err
		}
		// Each frozen row owns its peer edges. Never attach registry-scoped
		// dependencies to the session's original current workspace.
		ws := opening.Self().Clone()
		if p.Delta != nil {
			if err := r.restoreOpeningDelta(ctx, ws, p.Delta); err != nil {
				return out, err
			}
		}
		return checkpointAttach(ctx, r.srv, ws)
	}
	ws := &Workspace{Cwd: p.Cwd, ConfigFile: p.ConfigFile, LockFile: p.LockFile, selectedEnv: p.SelectedEnv, moduleClients: cloneSnapshotModuleClients(p.ModuleClients)}
	if !p.Git.Empty() {
		ref, err := thawEdge[*GitRef](ctx, r, p.Git)
		if err != nil {
			return out, err
		}
		ws.source = NewWorkspaceSourceGitRef(ref.Result)
		ws.Address = "git-ref://" + ref.Self().Ref.SHA
		ws.rootfs, err = pinnedWorkspaceTree(ctx, r.srv, ref)
		if err != nil {
			return out, err
		}
		if p.Image != nil {
			if err := r.restoreGitWorkspaceImage(ctx, ws, p); err != nil {
				return out, err
			}
		}
	} else {
		dir, err := thawEdge[*Directory](ctx, r, p.Directory)
		if err != nil {
			return out, err
		}
		if err := checkCheckpointWorkspaceDir(ctx, dir); err != nil {
			return out, err
		}
		ws.rootfs, ws.source = dir, NewWorkspaceSourceDirectory(dir)
		// The imported directory has a fresh synthetic call frame on each
		// open. Its recipe (ContentPreferredDigest's fallback) identifies
		// that runtime result, not the saved base. Use the filesystem's
		// content checksum, including its canonical empty-root case.
		snap, err := dir.Self().Snapshot.GetOrEval(ctx, dir.Result)
		if err != nil {
			return out, err
		}
		selected, err := dir.Self().Dir.GetOrEval(ctx, dir.Result)
		if err != nil {
			return out, err
		}
		digest, err := contenthash.Checksum(ctx, snap, selected, contenthash.ChecksumOpts{})
		if err != nil {
			return out, fmt.Errorf("checksum restored workspace directory: %w", err)
		}
		ws.Address = "directory://" + digest.String()
	}
	if !p.Changes.Empty() {
		ch, err := thawEdge[*Changeset](ctx, r, p.Changes)
		if err != nil {
			return out, err
		}
		if err := checkCheckpointWorkspaceChanges(ctx, ch); err != nil {
			return out, err
		}
		ws.source = NewWorkspaceSourceOverlay(ws.source, nil, nil, ch)
	}
	return checkpointAttach(ctx, r.srv, ws)
}
