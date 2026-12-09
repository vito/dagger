package core

import (
	"context"
	"crypto/rand"

	"fmt"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/opencontainers/go-digest"
)

// Frozen values live in a private serialization schema. Live tools and
// restored conversation values belong to srv, not to that schema.
type CheckpointSnapshotWriter struct {
	installed      checkpointModuleSet
	store          *agentcheckpoint.Store
	required       map[digest.Digest]bool
	srv, frozen    *dagql.Server
	graphCache     *dagql.Cache
	seen           map[uint64]snapshotEdge
	visiting       map[uint64]bool
	previous, next checkpointProjections
	opening        *checkpointOpeningCheckout // present only in trusted local agent saves
	agentHandle    string                     // registry-scoped owner of the tip being frozen
}

// A reader belongs to one LoadScoped result; none of its decoded rows or
// verified input facts may be carried over to another receipt.
type CheckpointSnapshotReader struct {
	installed checkpointModuleSet
	opening   *checkpointOpeningCheckout
	router    *LLMRouter // destination metadata snapshot for this restore only
	store     agentcheckpoint.BlobReader
	imageTars filesystemTarSizes
	srv       *dagql.Server
	seen      map[uint64]dagql.AnyObjectResult
}

// checkpointAttach installs a reconstructed core value without a receiver, ID
// arguments or lookup of a source-engine recipe. A fresh frame prevents
// conflating distinct restores (especially registry-scoped references).
func checkpointAttach[T dagql.Typed](ctx context.Context, srv *dagql.Server, v T) (out dagql.ObjectResult[T], err error) {
	return checkpointAttachAs(ctx, srv, v, "checkpointState")
}

func checkpointAttachAs[T dagql.Typed](ctx context.Context, srv *dagql.Server, v T, op string) (out dagql.ObjectResult[T], err error) {
	frame := &dagql.ResultCall{Kind: dagql.ResultCallKindSynthetic, SyntheticOp: op, Type: dagql.NewResultCallType(v.Type()), Args: []*dagql.ResultCallArg{{Name: "instance", Value: &dagql.ResultCallLiteral{Kind: dagql.ResultCallLiteralKindString, StringValue: rand.Text()}}}}
	detached, err := dagql.NewObjectResultForCall(v, srv, frame)
	if err != nil {
		return out, err
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return out, err
	}
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return out, err
	}
	res, err := cache.AttachResult(ctx, md.SessionID, srv, detached)
	if err != nil {
		return out, err
	}
	out, ok := res.(dagql.ObjectResult[T])
	if !ok {
		return out, fmt.Errorf("unexpected checkpoint result %T", res)
	}
	return out, nil
}
