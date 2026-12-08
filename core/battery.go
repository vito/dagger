package core

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
 "github.com/dagger/dagger/engine/agentcheckpoint"
 "github.com/opencontainers/go-digest"
)

// BatteryWriter and BatteryReader are scoped to one offline checkpoint. Slot
// names index a manifest, never the source or destination dagql cache.
type BatteryWriter struct {
 store *agentcheckpoint.Store
 required map[digest.Digest]bool
	srv *dagql.Server
	put func(context.Context, dagql.AnyObjectResult) (string, error)
}
type BatteryReader struct {
 store *agentcheckpoint.Store
	srv *dagql.Server
	get func(context.Context, string) (dagql.AnyObjectResult, error)
}

type batterySlot struct {
 PeerRequirements []string `json:"peers,omitempty"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

// batteryAttach installs a reconstructed core value without a receiver, ID
// arguments or lookup of a source-engine recipe. A fresh frame prevents
// conflating distinct restores (especially registry-scoped references).
func batteryAttach[T dagql.Typed](ctx context.Context, srv *dagql.Server, v T) (out dagql.ObjectResult[T], err error) {
	frame := &dagql.ResultCall{Kind: dagql.ResultCallKindSynthetic, SyntheticOp: "batteryState", Type: dagql.NewResultCallType(v.Type()), Args: []*dagql.ResultCallArg{{Name: "instance", Value: &dagql.ResultCallLiteral{Kind: dagql.ResultCallLiteralKindString, StringValue: rand.Text()}}}}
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
		return out, fmt.Errorf("unexpected battery result %T", res)
	}
	return out, nil
}
