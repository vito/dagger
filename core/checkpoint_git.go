package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/containerd/containerd/v2/core/mount"
	"github.com/dagger/dagger/dagql"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/util/gitutil"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// Only the pinned commit's closure travels. Copying a checkout's .git (or a
// shared mirror's packs) could disclose unrelated history, configuration and
// credentials. The destination intentionally has no remote or push route.
type checkpointGitRef struct {
	SHA           string          `json:"sha"`
	Pack          snapshotEdge    `json:"pack"`
	GitlinkImage  *oci.Descriptor `json:"gitlinkImage,omitempty"` // canonical base, shared with the workspace OCI image
	DiscardGitDir bool            `json:"discardGitDir,omitempty"`
}

func (*checkpointGitRef) snapshotName() string { return "FrozenGitRef" }

func (p *checkpointGitRef) snapshotImages(visit func(oci.Descriptor, bool) error) error {
	if p.GitlinkImage != nil {
		return visit(*p.GitlinkImage, false)
	}
	return nil
}

func (p *checkpointGitRef) snapshotEdges(visit snapshotEdgeVisitor) error {
	if p.Pack.Empty() {
		return fmt.Errorf("missing Git history pack")
	}
	return visit(&p.Pack, "File")
}

func (w *CheckpointSnapshotWriter) gitRef(ctx context.Context, obj dagql.ObjectResult[*GitRef]) (_ dagql.AnyObjectResult, rerr error) {
	ref := obj.Self()
	if ref == nil || ref.Ref == nil || !IsFullGitSHA(ref.Ref.SHA) || ref.Repo.Self() == nil {
		return nil, fmt.Errorf("checkpoint requires a pinned Git ref")
	}
	switch backend := ref.Backend.(type) {
	case *LocalGitRef:
		if backend.Ref == nil || backend.SHA != ref.Ref.SHA {
			return nil, fmt.Errorf("checkpoint Git pin does not match its backend")
		}
		if backend.repo == nil || backend.repo.Directory.Self() == nil || len(backend.repo.Directory.Self().Services) != 0 {
			return nil, fmt.Errorf("checkpoint requires local Git storage without services")
		}
		if err := backend.repo.ValidateSelfContained(ctx); err != nil {
			return nil, err
		}
		if anchor := backend.repo.HistorySource.Self(); anchor != nil {
			remote, ok := anchor.Backend.(*RemoteGitRef)
			if !ok || !checkpointRemoteReadable(remote.repo) {
				return nil, fmt.Errorf("checkpoint cannot hydrate credential- or service-bound Git history")
			}
		}
	case *RemoteGitRef:
		if backend.Ref == nil || backend.SHA != ref.Ref.SHA {
			return nil, fmt.Errorf("checkpoint Git pin does not match its backend")
		}
		if !checkpointRemoteReadable(backend.repo) {
			return nil, fmt.Errorf("checkpoint cannot capture credential- or service-bound Git history")
		}
	default:
		return nil, fmt.Errorf("checkpoint does not support Git backend %T", ref.Backend)
	}

	ctx, cancel := context.WithTimeout(ctx, gitBundleCommandTimeout)
	defer cancel()
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	key := projectionKey(obj, "git-pack")
	prior, reuse := w.previous[key]
	// Only hold the source (possibly a locked, shared remote mirror) for
	// validation and packing, not for snapshot allocation or commit.
	var hasGitlinks bool
	packHistory := func(root string) error {
		return ref.Backend.mount(ctx, 0, false, func(ctx context.Context, git *gitutil.GitCLI) error {
			if _, local := ref.Backend.(*LocalGitRef); local {
				// Run even on reuse, after a legitimate owned shallow base has
				// hydrated. Never reinterpret a grafted/replaced local history.
				if err := workspaceExportBaseStorageReady(ctx, git, ref.Ref.SHA); err != nil {
					return err
				}
			}
			links, err := pinnedGitlinks(ctx, git, ref.Ref.SHA)
			if err != nil {
				return err
			}
			hasGitlinks = len(links) != 0
			if !hasGitlinks {
				// Even if HEAD no longer uses submodules, its ancestors must
				// never interpret .gitmodules URLs after restore.
				previous, err := git.Run(ctx, "rev-list", "--full-history", "--max-count=1", ref.Ref.SHA, "--", ".gitmodules")
				if err != nil {
					return err
				}
				hasGitlinks = len(previous) != 0
			}
			if reuse {
				return nil
			}
			if err := writeCheckpointGitPack(ctx, git, ref.Ref.SHA, root, hasGitlinks); err != nil {
				return err
			}
			// The whole parentless snapshot goes on the wire, not just the
			// file. Never export a scratch repo left by failed cleanup.
			entries, err := os.ReadDir(root)
			if err != nil {
				return err
			}
			if len(entries) != 1 || entries[0].Name() != "history.pack" || !entries[0].Type().IsRegular() {
				return errors.New("unexpected contents of checkpoint Git pack root")
			}
			return checkCheckpointTree(filepath.Join(root, "history.pack"))
		})
	}
	// The generated file has no session authority. Only its bytes are
	// reusable: attach fresh rows and bind the GitRef's current peer edges.
	packCtx := context.WithValue(ctx, snapshotPeersKey{}, []string(nil))
	spec := checkpointFilesystem{Kind: "File", Name: "history.pack"}
	var leaf dagql.AnyObjectResult
	if reuse {
		if err := packHistory(""); err != nil {
			return nil, fmt.Errorf("checkpoint Git history: %w", err)
		}
		spec.Bundle = prior.bundle
		w.required[spec.Bundle], w.required[prior.layer] = true, true
		w.next.record(key, prior)
		leaf, err = freezePayload(packCtx, w, &spec)
	} else {
		snap, snapErr := checkpointGitSnapshot(ctx, q, packHistory)
		if snapErr != nil {
			return nil, fmt.Errorf("checkpoint Git history: %w", snapErr)
		}
		defer func() { rerr = errors.Join(rerr, snap.Release(context.WithoutCancel(ctx))) }()
		leaf, err = w.freezeSnapshotProjection(packCtx, snap, q.Platform(), spec, key)
	}
	if err != nil {
		return nil, fmt.Errorf("checkpoint Git pack file: %w", err)
	}
	id, err := leaf.ID()
	if err != nil {
		return nil, err
	}
	pack := snapshotEdge{Row: id.EngineResultID(), value: leaf}
	p := &checkpointGitRef{SHA: ref.Ref.SHA, Pack: pack, DiscardGitDir: ref.Repo.Self().DiscardGitDir}
	if hasGitlinks {
		// Own only the canonical source view: the superproject pack has
		// gitlink IDs but no submodule objects. Share the same base layer
		// with workspace images, including dirty ones.
		tree, err := pinnedWorkspaceTree(ctx, w.srv, obj)
		if err != nil {
			return nil, err
		}
		// Don't initiate new submodule downloads to serialize a GitRef.
		// Only an already materialized canonical checkout owns their bytes.
		if _, err := workspaceImageSelection(ctx, tree); err != nil {
			return nil, fmt.Errorf("checkpoint gitlink content: %w", err)
		}
		var views []workspaceImageView
		image, err := w.gitWorkspaceImage(ctx, tree, tree, nil, &views)
		if err != nil {
			return nil, err
		}
		p.GitlinkImage = &image
	}
	return freezePayload(ctx, w, p)
}

func checkpointRemoteReadable(repo *RemoteGitRepository) bool {
	return repo != nil && repo.URL != nil && repo.URL.User == nil && repo.AuthUsername == "" && len(repo.Services) == 0 && repo.SSHAuthSocket.Self() == nil && repo.AuthToken.Self() == nil && repo.AuthHeader.Self() == nil
}

func checkpointGitSnapshot(ctx context.Context, q *Query, populate func(string) error) (bkcache.ImmutableRef, error) {
	mut, err := q.SnapshotManager().New(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := MountRef(ctx, mut, func(root string, _ *mount.Mount) error { return populate(root) }); err != nil {
		return nil, errors.Join(err, mut.Release(context.WithoutCancel(ctx)))
	}
	snap, err := mut.Commit(ctx)
	if err != nil {
		return nil, errors.Join(err, mut.Release(context.WithoutCancel(ctx)))
	}
	return snap, nil
}

func checkpointGitInit(ctx context.Context, dir, sha string) error {
	// The Git schema currently resolves pinned commits by SHA-1. A
	// SHA-256 pack would import but the restored workspace could not
	// select its tree by commit.
	if !IsFullGitSHA(sha) || len(sha) != 40 {
		return fmt.Errorf("checkpoint Git commit must be a full SHA-1")
	}
	_, err := runGitEnv(ctx, dir, "init", "--bare", "--quiet", "--template=", "--object-format=sha1")
	return err
}

// The scratch repository borrows only objects, never Git's config, replace
// refs, grafts or shallow boundary. A missing parent fails the pack walk.
func writeCheckpointGitPack(ctx context.Context, source *gitutil.GitCLI, sha, root string, hasGitlinkImage bool) error {
	scratch, err := os.MkdirTemp(root, "scratch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	if err := checkpointGitInit(ctx, scratch, sha); err != nil {
		return err
	}
	if err := packGitBundlePrerequisites(ctx, source, scratch, []*gitutil.Ref{{SHA: sha}}); err != nil {
		return err
	}
	if err := checkpointGitTreeIsOffline(ctx, scratch, sha, hasGitlinkImage); err != nil {
		return err
	}
	packs, err := filepath.Glob(filepath.Join(scratch, "objects", "pack", "*.pack"))
	if err != nil || len(packs) != 1 {
		return fmt.Errorf("expected one Git history pack, found %d (%v)", len(packs), err)
	}
	// Match the reader's policy before publishing: even a valid modern
	// tip can have an ancestor that fails strict Git object validation.
	if _, err := runGitEnv(ctx, scratch, "index-pack", "--verify", "--strict", packs[0]); err != nil {
		return fmt.Errorf("invalid checkpoint Git pack: %w", err)
	}
	// The timestamp of this transport-only file isn't Git history. If it
	// reflects pack creation time, the tar layer (including all pack bytes)
	// gets a new digest on every save even when the pack itself is identical.
	epoch := time.Unix(0, 0)
	if err := os.Chtimes(packs[0], epoch, epoch); err != nil {
		return err
	}
	return os.Rename(packs[0], filepath.Join(root, "history.pack"))
}

// A checkout that needs a gitlink would initialize its submodule from an
// external repository. A single-repository pack cannot authorize that read.
var errCheckpointGitlinks = errors.New("checkpoint Git trees with submodules are not supported")

func checkpointGitTreeIsOffline(ctx context.Context, dir, sha string, hasGitlinkImage bool) error {
	modes, err := runGitEnv(ctx, dir, "ls-tree", "--format=%(objectmode)", "-r", sha)
	if err != nil {
		return err
	}
	if strings.Contains(modes, "160000\n") {
		if !hasGitlinkImage {
			return errCheckpointGitlinks
		}
		return nil // historical checkouts also use only the pinned gitlink image
	}
	// Historical refs are selectable too. Don't publish a repository that
	// can initialize a removed dependency by its URL on a later checkout.
	last, err := runGitEnv(ctx, dir, "rev-list", "--full-history", "--max-count=1", sha, "--", ".gitmodules")
	if err != nil {
		return err
	}
	if (last != "") != hasGitlinkImage {
		return errors.New("checkpoint Git history and submodule configuration image do not match")
	}
	return nil
}

// A fresh bare repo has no alternates, shallow boundaries, hooks, or
// upstreams. Verify the pack and its connectivity before publishing the ref.
func readCheckpointGitPack(ctx context.Context, pack io.Reader, sha, root string, hasGitlinkImage bool) error {
	if err := checkpointGitInit(ctx, root, sha); err != nil {
		return err
	}
	if _, err := runWorkspaceCommitGitInput(ctx, root, nil, pack, "index-pack", "--stdin", "--strict"); err != nil {
		return fmt.Errorf("import checkpoint Git pack: %w", err)
	}
	kind, err := runGitEnv(ctx, root, "cat-file", "-t", sha)
	if err != nil || strings.TrimSpace(kind) != "commit" {
		return fmt.Errorf("checkpoint Git pack does not contain expected commit %s", sha)
	}
	if err := checkpointGitTreeIsOffline(ctx, root, sha, hasGitlinkImage); err != nil {
		return err
	}
	if _, err := runGitEnv(ctx, root, "update-ref", "--no-deref", "HEAD", sha); err != nil {
		return err
	}
	out, err := runGitEnv(ctx, root, "fsck", "--connectivity-only", "--no-reflogs", "--unreachable")
	if err != nil {
		return fmt.Errorf("invalid checkpoint Git history: %w", err)
	}
	if strings.TrimSpace(out) != "" {
		return fmt.Errorf("checkpoint Git pack includes objects outside the pinned commit")
	}
	return nil
}

func (r *CheckpointSnapshotReader) gitRef(ctx context.Context, p *checkpointGitRef) (res dagql.ObjectResult[*GitRef], _ error) {
	if !IsFullGitSHA(p.SHA) || p.Pack.Empty() {
		return res, fmt.Errorf("invalid checkpoint Git ref")
	}
	file, err := thawEdge[*File](ctx, r, p.Pack)
	if err != nil {
		return res, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitBundleCommandTimeout)
	defer cancel()
	q, err := CurrentQuery(ctx)
	if err != nil {
		return res, err
	}
	pack, err := file.Self().Open(ctx, file)
	if err != nil {
		return res, err
	}
	defer pack.Close()
	snap, err := checkpointGitSnapshot(ctx, q, func(root string) error { return readCheckpointGitPack(ctx, pack, p.SHA, root, p.GitlinkImage != nil) })
	if err != nil {
		return res, err
	}
	d := &Directory{Platform: q.Platform(), Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
	d.SetPath("/")
	d.SetSnapshot(snap)
	dir, err := checkpointAttach(ctx, r.srv, d)
	if err != nil {
		return res, errors.Join(err, d.OnRelease(context.WithoutCancel(ctx)))
	}
	local := &LocalGitRepository{Directory: dir}
	if p.GitlinkImage != nil {
		image, err := r.readFilesystemImage(ctx, *p.GitlinkImage, false)
		if err != nil {
			return res, err
		}
		tree, err := r.loadWorkspaceImageTree(ctx, image, nil, false)
		if err != nil {
			return res, err
		}
		local.Gitlinks = &GitlinkSnapshot{Tree: tree, Commit: p.SHA}
	}
	pinned := &gitutil.Ref{SHA: p.SHA}
	// A recorded empty selection means detached, with no remote. Do not
	// sample the opening client's Git config to replace it.
	repo, err := checkpointAttach(ctx, r.srv, &GitRepository{Backend: local, Remote: &gitutil.Remote{Head: pinned}, DiscardGitDir: p.DiscardGitDir, UpstreamRemote: new(string)})
	if err != nil {
		return res, err
	}
	return checkpointAttach(ctx, r.srv, &GitRef{Repo: repo, Ref: pinned, Backend: &LocalGitRef{Ref: pinned, repo: local}})
}
