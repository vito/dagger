package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/dagger/dagger/core/workspace"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/util/gitutil"
	"github.com/opencontainers/go-digest"
)

// Local receipts can depend on the opening client's matching immutable HEAD.
// No string in this descriptor is a path, URL, result ID or executable recipe.
// In particular a gitlink never authorizes fetching its repository on restore.
type checkpointCheckoutMatch struct {
	Origin digest.Digest `json:"origin"`
	SHA    string        `json:"sha"`
	State  digest.Digest `json:"state"`
}

type openingBaseKey struct{}

// IsOpeningBaseProbe distinguishes checking a committed checkout base from
// importing a working tree. The former must not prompt or discover credentials.
func IsOpeningBaseProbe(ctx context.Context) bool {
	_, ok := ctx.Value(openingBaseKey{}).(checkpointCheckoutMatch)
	return ok
}

// CheckOpeningBaseIdentity compares an independently selected destination
// before materializing its Git tree. Neither SHA nor origin in the receipt
// is an input to Git resolution.
func CheckOpeningBaseIdentity(ctx context.Context, sha, remote string) error {
	want, _ := ctx.Value(openingBaseKey{}).(checkpointCheckoutMatch)
	if want.SHA != "" && want.SHA != sha {
		return errors.New("opening checkout HEAD does not match checkpoint")
	}
	if want.Origin != "" && digest.FromString(workspace.NormalizeGitRemote(remote)) != want.Origin {
		return errors.New("opening checkout remote does not match checkpoint")
	}
	return nil
}

type checkpointOpeningCheckout struct {
	value dagql.ObjectResult[*Workspace]
	match checkpointCheckoutMatch
	// Settings selected from the verified installation's constructor schema.
	slots map[string]string
	// Lookup key of the live workspace, which may track a different fetch remote.
	ownerScope *checkpointCredentialScope
}

func (m checkpointCheckoutMatch) validate() error {
	if m.Origin.Validate() != nil || m.Origin.Algorithm() != digest.SHA256 || m.State.Validate() != nil || m.State.Algorithm() != digest.SHA256 || len(m.SHA) != 40 || !IsFullGitSHA(m.SHA) {
		return errors.New("invalid opening checkout fingerprint")
	}
	return nil
}

func checkoutMatch(ctx context.Context, ws *Workspace) (checkpointCheckoutMatch, error) {
	return checkoutMatchWithSlots(ctx, ws, nil)
}
func checkoutMatchWithSlots(ctx context.Context, ws *Workspace, slots map[string]string) (m checkpointCheckoutMatch, err error) {
	if ws == nil || ws.ClientID != "" || ws.HostPath() != "" || ws.mounts.Self() != nil || len(ws.mountPoints) != 0 || ws.compatWorkspace != nil || len(ws.clientModules) != 0 || ws.rootfs.Self() == nil || len(ws.rootfs.Self().Services) != 0 {
		return m, errors.New("opening checkout must be a frozen workspace without client routes or mounts")
	}
	src, ok := ws.Source().(*WorkspaceSourceGitRef)
	if !ok || src.Ref.Self() == nil {
		return m, errors.New("opening checkout must be a clean Git snapshot")
	}
	ref := src.Ref.Self()
	backend, ok := ref.Backend.(*RemoteGitRef)
	if !ok || ref.Ref == nil || backend.Ref == nil || backend.SHA != ref.Ref.SHA || ref.Repo.Self() == nil {
		return m, errors.New("opening checkout must have a pinned remote Git base")
	}
	repo := ref.Repo.Self()
	remote := backend.repo
	if repo.Backend != remote || !checkpointRemoteReadable(remote) || remote.URL.Scheme != gitutil.HTTPSProtocol || remote.SSHKnownHosts != "" {
		return m, errors.New("opening checkout must have an unauthenticated HTTPS source")
	}
	origin := WorkspaceOrigin(ws)
	if origin == "" {
		return m, errors.New("opening checkout has no origin")
	}
	tree, err := ws.rootfs.Self().Digest(ctx, ws.rootfs)
	if err != nil {
		return m, err
	}
	overlay, err := checkpointOpeningOverlay(ws.UserConfigOverlay(), slots)
	if err != nil {
		return m, err
	}
	// These are all comparisons, including the checkout's configured remotes
	// and potentially private user settings. Only the digest leaves the cut.
	state, err := json.Marshal([]any{
		"opening-checkout/v1", remote.URL.Remote(), ref.Ref.Name,
		repo.Remotes, repo.UpstreamRemote, repo.DiscardGitDir, remote.Platform,
		tree, ws.Address, ws.Cwd, ws.ConfigFile, ws.LockFile,
		ws.selectedEnv, ws.userConfigKey, ws.moduleClients, overlay,
	})
	if err != nil {
		return m, err
	}
	m = checkpointCheckoutMatch{digest.FromString(origin), ref.Ref.SHA, digest.FromBytes(state)}
	return m, m.validate()
}

// Strip only the direct setting for a verified constructor binding. The
// rest of the user's overlay, including code, pins and environments, is
// compared exactly. Work on copies: the live installation needs its settings.
func checkpointOpeningOverlay(in *workspace.UserWorkspaceOverlay, slots map[string]string) (string, error) {
	if in == nil || len(slots) == 0 {
		return workspace.EncodeUserWorkspaceOverlay(in)
	}
	out := *in
	out.Modules = maps.Clone(in.Modules)
	for name, slot := range slots {
		m, ok := out.Modules[name]
		if !ok {
			continue
		}
		m.Settings = maps.Clone(m.Settings)
		for k := range m.Settings {
			if strings.EqualFold(k, slot) {
				delete(m.Settings, k)
			}
		}
		out.Modules[name] = m
		if len(m.Settings) == 0 && m.Pin == "" && m.Source == "" {
			delete(out.Modules, name)
		}
	}
	if len(out.Modules) == 0 && len(out.Env) == 0 {
		return "", nil
	}
	return workspace.EncodeUserWorkspaceOverlay(&out)
}

// Only select the normal main client's own snapshot. Never evaluate a selector
// or argument from the receipt. Cache the checked destination only for this cut.
func (o *checkpointOpeningCheckout) resolve(ctx context.Context, srv *dagql.Server, want checkpointCheckoutMatch) (v dagql.ObjectResult[*Workspace], err error) {
	if o == nil {
		return v, errors.New("receipt requires the opening client's matching checkout")
	}
	if err := want.validate(); err != nil {
		return v, err
	}
	if _, err := o.snapshot(context.WithValue(ctx, openingBaseKey{}, want), srv); err != nil {
		return v, err
	}
	if o.match != want {
		return v, errors.New("opening checkout commit, content or configuration does not match checkpoint")
	}
	return o.value, nil
}

// Shared by workspace and tool binding checks: one noninteractive read of
// independently selected inputs for the cut. Refresh user configuration so
// an old session's cached overrides cannot approve a mismatched reconnect.
func (o *checkpointOpeningCheckout) snapshot(ctx context.Context, srv *dagql.Server) (v dagql.ObjectResult[*Workspace], err error) {
	if o == nil {
		return v, errors.New("checkpoint requires a local opening checkout")
	}
	if o.value.Self() == nil {
		var live dagql.ObjectResult[*Workspace]
		if err := srv.Select(ctx, srv.Root(), &live, dagql.Selector{Field: "currentWorkspace"}); err != nil {
			return v, err
		}
		// The live workspace's user-config key names origin, not necessarily
		// the remote its branch tracks. Compare the actual captured remote.
		if !IsOpeningBaseProbe(ctx) {
			ctx = context.WithValue(ctx, openingBaseKey{}, checkpointCheckoutMatch{})
		}
		if err := srv.Select(ctx, live, &v, dagql.Selector{Field: "withUserConfig"}, dagql.Selector{Field: "snapshot"}); err != nil {
			return v, fmt.Errorf("snapshot opening checkout: %w", err)
		}
		match, err := checkoutMatchWithSlots(ctx, v.Self(), o.slots)
		if err != nil {
			return v, err
		}
		o.value, o.match = v, match
		o.ownerScope = checkpointOwnerScope(live.Self())
		if o.ownerScope != nil && v.Self().SelectedEnv() != "" {
			o.ownerScope.Env = digest.FromString(v.Self().SelectedEnv())
		}
	}
	return o.value, nil
}

func (w *CheckpointSnapshotWriter) openingWorkspace(ctx context.Context, ws *Workspace) (dagql.AnyObjectResult, error) {
	base := ws
	overlay, dirty := ws.Source().(*WorkspaceSourceOverlay)
	if dirty {
		if len(overlay.TouchedPaths) != 0 || len(overlay.SeededPaths) != 0 || overlay.Changes.Self() == nil {
			return nil, errors.New("incomplete or host-backed opening checkout overlay")
		}
		if _, err := workspaceImageSelection(ctx, overlay.Changes.Self().Before); err != nil {
			return nil, err // never force an overlay producer to fingerprint it
		}
		base = ws.Clone()
		base.source, base.rootfs = overlay.Base, overlay.Changes.Self().Before
	}
	m, err := checkoutMatchWithSlots(ctx, base, w.opening.slots)
	if err != nil {
		return nil, err
	}
	if _, err := w.opening.resolve(ctx, w.srv, m); err != nil {
		return nil, err
	}
	p := &checkpointWorkspace{Opening: &m}
	if dirty {
		p.Delta, err = w.openingDelta(ctx, overlay.Changes)
		if err != nil {
			return nil, fmt.Errorf("checkpoint opening checkout edits: %w", err)
		}
	}
	return freezePayload(ctx, w, p)
}
