package core

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"strings"

	"github.com/dagger/dagger/dagql"
)

// An unevaluated selection may replay against a Directory that the cut already
// saves in its own right. Never widen the selected input to its parent merely
// to make replay possible: the unselected siblings could be private.
type checkpointSelection struct {
	Parent snapshotEdge `json:"parent"`
	Kind   string       `json:"kind"`
	Path   string       `json:"path"`
}

func (*checkpointSelection) snapshotName() string { return "FrozenSelection" }
func (s *checkpointSelection) validPath() bool {
	return fs.ValidPath(s.Path) && s.Path != "." && !strings.ContainsAny(s.Path, "\\\x00")
}
func (s *checkpointSelection) validate() error {
	if (s.Kind != "File" && s.Kind != "Directory") || !s.validPath() || s.Parent.Empty() {
		return errors.New("invalid checkpoint filesystem selection")
	}
	return nil
}
func (s *checkpointSelection) snapshotEdges(visit snapshotEdgeVisitor) error {
	if err := s.validate(); err != nil {
		return err
	}
	return visit(&s.Parent, "Directory")
}

// Only live, independently owned operands; never addresses from a receipt.
type checkpointSelectionRoots struct{}

var errCheckpointPendingProducer = errors.New("pending filesystem producer has no safe checkpoint replay")

func (w *CheckpointSnapshotWriter) filesystemOrSelection(ctx context.Context, o dagql.AnyObjectResult, accepted ...dagql.SessionResourceHandle) (dagql.AnyObjectResult, error) {
	if w.opening == nil {
		return w.filesystem(ctx, o, accepted...)
	}
	var parent dagql.ObjectResult[*Directory]
	s := &checkpointSelection{Kind: o.Type().Name()}
	switch x := o.(type) {
	case dagql.ObjectResult[*Directory]:
		if lazy, ok := x.Self().Lazy.(*DirectorySubdirectoryLazy); ok && !lazy.ResolveBrokenSymlinks && len(x.Self().Services) == 0 {
			parent, s.Path = lazy.Parent, lazy.Subdir
		}
	case dagql.ObjectResult[*File]:
		if lazy, ok := x.Self().Lazy.(*FileSubfileLazy); ok && len(x.Self().Services) == 0 {
			parent, s.Path = lazy.Parent, lazy.Path
		}
	}
	// Preserve an admitted selection even after evaluation: copying the
	// selected path in isolation could lose its internal symlink target.
	s.Path = strings.TrimPrefix(s.Path, "./")
	if parent.Self() != nil && s.validPath() {
		id, err := parent.ID()
		if err != nil {
			return nil, err
		}
		s.Parent = w.seen[id.EngineResultID()]
		roots, _ := ctx.Value(checkpointSelectionRoots{}).(map[uint64]bool)
		if s.Parent.Empty() && roots[id.EngineResultID()] {
			s.Parent, err = w.edge(ctx, parent)
			if err != nil {
				return nil, err
			}
		}
		if prev, ok := dagql.UnwrapAs[*frozen[*checkpointSelection]](s.Parent.value); ok {
			s.Parent, s.Path = prev.State.Parent, path.Join(prev.State.Path, s.Path)
		}
		if _, ok := dagql.UnwrapAs[*frozen[*checkpointFilesystem]](s.Parent.value); ok {
			return freezePayload(ctx, w, s)
		}
	}
	if !dagql.HasPendingLazyComputation(o) {
		return w.filesystem(ctx, o, accepted...)
	}
	return nil, errCheckpointPendingProducer
}

func (r *CheckpointSnapshotReader) selection(ctx context.Context, s *checkpointSelection) (dagql.AnyObjectResult, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	if _, ok := dagql.UnwrapAs[*frozen[*checkpointFilesystem]](s.Parent.value); !ok {
		return nil, errors.New("checkpoint selection needs a saved Directory")
	}
	parent, err := thawEdge[*Directory](ctx, r, s.Parent)
	if err != nil {
		return nil, err
	}
	// Use the same lazy core operation as the original producer. Nothing
	// here can load a recipe, invoke module code or resolve host defaults.
	if s.Kind == "File" {
		f, err := parent.Self().Subfile(ctx, parent, s.Path)
		if err != nil {
			return nil, err
		}
		return checkpointAttach(ctx, r.srv, f)
	}
	d, err := parent.Self().Subdirectory(ctx, parent, s.Path, false)
	if err != nil {
		return nil, err
	}
	return checkpointAttach(ctx, r.srv, d)
}
