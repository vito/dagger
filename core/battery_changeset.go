package core

import (
	"context"
	"fmt"

	"github.com/dagger/dagger/dagql"
)

// These are the two selected directory values, not a re-executable diff
// recipe. Keep both, including deletions that exist only in Before.
type batteryChangeset struct {
	Before snapshotEdge `json:"before"`
	After  snapshotEdge `json:"after"`
}

func (*batteryChangeset) snapshotName() string { return "FrozenChangeset" }

func (p *batteryChangeset) snapshotEdges(visit snapshotEdgeVisitor) error {
	if p.Before.Empty() || p.After.Empty() {
		return fmt.Errorf("checkpoint changeset requires before and after directories")
	}
	if err := visit(&p.Before, "Directory"); err != nil {
		return err
	}
	return visit(&p.After, "Directory")
}

func (w *BatteryWriter) changeset(ctx context.Context, ch dagql.ObjectResult[*Changeset]) (dagql.AnyObjectResult, error) {
	if ch.Self() == nil || ch.Self().Before.Self() == nil || ch.Self().After.Self() == nil {
		return nil, fmt.Errorf("checkpoint changeset requires before and after directories")
	}
	before, err := w.edge(ctx, ch.Self().Before)
	if err != nil {
		return nil, err
	}
	after, err := w.edge(ctx, ch.Self().After)
	if err != nil {
		return nil, err
	}
	return freezePayload(ctx, w, &batteryChangeset{Before: before, After: after})
}

func (r *BatteryReader) changeset(ctx context.Context, p *batteryChangeset) (dagql.ObjectResult[*Changeset], error) {
	var zero dagql.ObjectResult[*Changeset]
	before, err := thawEdge[*Directory](ctx, r, p.Before)
	if err != nil {
		return zero, err
	}
	after, err := thawEdge[*Directory](ctx, r, p.After)
	if err != nil {
		return zero, err
	}
	ch, err := NewChangeset(ctx, before, after)
	if err != nil {
		return zero, err
	}
	return batteryAttach(ctx, r.srv, ch)
}
