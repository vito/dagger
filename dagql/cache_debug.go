package dagql

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/dagger/dagger/dagql/egraph"
	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/slog"
	"github.com/dagger/dagger/engine/wcprof"
	"github.com/opencontainers/go-digest"
)

const (
	debugEGraphTrace       = false
	egraphTraceFormatV1    = 1
	egraphTraceMessageName = "dagql_egraph_trace"
)

type EGraphDebugSnapshot struct {
	OfferOwners        []CacheDebugOfferOwner     `json:"offer_owners,omitempty"`
	TraceFormatVersion int                        `json:"trace_format_version"`
	BootID             string                     `json:"boot_id"`
	CapturedAtSeq      uint64                     `json:"captured_at_seq"`
	CapturedAtTime     string                     `json:"captured_at_time"`
	Results            []EGraphDebugResult        `json:"results"`
	Terms              []EGraphDebugTerm          `json:"terms"`
	ResultTerms        []EGraphDebugResultTerm    `json:"result_terms"`
	Digests            []EGraphDebugDigestMapping `json:"digests"`
	EqClasses          []EGraphDebugEqClass       `json:"eq_classes"`
}

// CacheDebugSnapshot is the streamed /debug/dagql/cache snapshot.
//
// EngineInstance names the engine instance that owns the cache, when the
// cache was given one: the service.instance.id of its telemetry.
type CacheDebugSnapshot struct {
	OfferOwners             []CacheDebugOfferOwner        `json:"offer_owners,omitempty"`
	TraceFormatVersion      int                           `json:"trace_format_version"`
	BootID                  string                        `json:"boot_id"`
	EngineInstance          string                        `json:"engine_instance,omitempty"`
	CapturedAtSeq           uint64                        `json:"captured_at_seq"`
	CapturedAtTime          string                        `json:"captured_at_time"`
	SessionResults          []CacheDebugSessionResults    `json:"session_results,omitempty"`
	Results                 []CacheDebugResult            `json:"results"`
	ResultDigestIndexes     []CacheDebugResultDigestIndex `json:"result_digest_indexes"`
	Terms                   []EGraphDebugTerm             `json:"terms"`
	ResultTerms             []EGraphDebugResultTerm       `json:"result_terms"`
	Digests                 []EGraphDebugDigestMapping    `json:"digests"`
	EqClasses               []EGraphDebugEqClass          `json:"eq_classes"`
	OngoingCalls            []CacheDebugOngoingCall       `json:"ongoing_calls,omitempty"`
	OngoingArbitraryCalls   []CacheDebugArbitraryCall     `json:"ongoing_arbitrary_calls,omitempty"`
	CompletedArbitraryCalls []CacheDebugArbitraryCall     `json:"completed_arbitrary_calls,omitempty"`
}

// EGraphDebugResult describes one result. PersistedEdgeExpiresAtUnix is the
// retention edge's own expiry (0: none), distinct from the result's expiry.
type EGraphDebugResult struct {
	SharedResultID             uint64                     `json:"shared_result_id"`
	OutputEqClassIDs           []uint64                   `json:"output_eq_class_ids,omitempty"`
	RecordType                 string                     `json:"record_type,omitempty"`
	Description                string                     `json:"description,omitempty"`
	TypeName                   string                     `json:"type_name,omitempty"`
	IncomingOwnershipCount     int64                      `json:"incoming_ownership_count"`
	HasValue                   bool                       `json:"has_value"`
	PayloadState               string                     `json:"payload_state"`
	HasPersistedEdge           bool                       `json:"has_persisted_edge"`
	PersistedEdgeUnpruneable   bool                       `json:"persisted_edge_unpruneable"`
	PersistedEdgeExpiresAtUnix int64                      `json:"persisted_edge_expires_at_unix,omitempty"`
	Replacements               uint64                     `json:"replacements,omitempty"`
	Indexed                    bool                       `json:"indexed,omitempty"`
	ExplicitDeps               []uint64                   `json:"explicit_dep_ids,omitempty"`
	HeldDependencyResults      int                        `json:"held_dependency_results_count"`
	SnapshotLinks              []PersistedSnapshotRefLink `json:"snapshot_links,omitempty"`
	// FromImage reports that the engine image ships the entry: its merge at
	// start gave it an image holding (FromImage), so every engine of the
	// image has it, and the engine never exports it.
	FromImage bool `json:"from_image,omitempty"`
}

type CacheDebugResult struct {
	EGraphDebugResult
	ResultCallTooLarge                    bool        `json:"result_call_too_large,omitempty"`
	ValueState                            any         `json:"value_state,omitempty"`
	ResultCall                            *ResultCall `json:"result_call,omitempty"`
	ResultCallRecipeDigest                string      `json:"result_call_recipe_digest,omitempty"`
	ResultCallRecipeDigestError           string      `json:"result_call_recipe_digest_error,omitempty"`
	ResultCallContentPreferredDigest      string      `json:"result_call_content_preferred_digest,omitempty"`
	ResultCallContentPreferredDigestError string      `json:"result_call_content_preferred_digest_error,omitempty"`
	ResultCallInputDigests                []string    `json:"result_call_input_digests,omitempty"`
	ResultCallInputDigestsError           string      `json:"result_call_input_digests_error,omitempty"`
	// AssociatedTermIDs are the result's terms in ResultTerms.
	AssociatedTermIDs         []uint64         `json:"associated_term_ids,omitempty"`
	IndexedDigests            []string         `json:"indexed_digests,omitempty"`
	ExpiresAtUnix             int64            `json:"expires_at_unix,omitempty"`
	CreatedAtUnixNano         int64            `json:"created_at_unix_nano,omitempty"`
	LastUsedAtUnixNano        int64            `json:"last_used_at_unix_nano,omitempty"`
	CacheUsageSizeByIdentity  map[string]int64 `json:"cache_usage_size_by_identity,omitempty"`
	PersistedEnvelopeKind     string           `json:"persisted_envelope_kind,omitempty"`
	PersistedEnvelopeTypeName string           `json:"persisted_envelope_type_name,omitempty"`
	// CompleteParts are the address keys of the entry's complete parts, as
	// dagger.io/cache.parts names them: those its current record reports
	// locally complete. When the snapshot could not read the current record,
	// because an evaluation was in flight or the value changed while the
	// snapshot prepared, they are only the parts the entry's gate has settled,
	// a subset, and CompletePartsPartial says so.
	CompleteParts        []string `json:"complete_parts,omitempty"`
	CompletePartsPartial bool     `json:"complete_parts_partial,omitempty"`
	// OfferedParts are the address keys of the parts the Cloud offers the
	// entry, and CloudHolding what the entry knows of its Cloud counterpart.
	OfferedParts []string                `json:"offered_parts,omitempty"`
	CloudHolding *CacheDebugCloudHolding `json:"cloud_holding,omitempty"`
	// Run is the run the entry's value is of where that isn't a run of its
	// own: one it took from another entry, or was given by a merge
	// (sharedResult.run).
	Run *RunName `json:"run,omitempty"`
	// RunOfImage says that Run is an engine image's (sharedResult.runOfImage).
	RunOfImage bool `json:"run_of_image,omitempty"`
}

// CacheDebugCloudHolding is an engine entry's Cloud holding: the Cloud entry
// the latest message named, whether it stores a record, and the record's
// expiry.
type CacheDebugCloudHolding struct {
	Number        uint64 `json:"number"`
	Stored        bool   `json:"stored"`
	ExpiresAtUnix int64  `json:"expires_at_unix,omitempty"`
}

type CacheDebugResultDigestIndex struct {
	Digest          string   `json:"digest"`
	SharedResultIDs []uint64 `json:"shared_result_ids"`
}

type EGraphDebugTerm struct {
	TermID     uint64   `json:"term_id"`
	SelfDigest string   `json:"self_digest"`
	InputEqIDs []uint64 `json:"input_eq_ids"`
	TermDigest string   `json:"term_digest"`
	OutputEqID uint64   `json:"output_eq_id"`
}

type EGraphDebugInputProvenance struct {
	Kind string `json:"kind"`
}

// EGraphDebugResultTerm is a term that gave a result. The terms of a class are
// listed for its lowest-numbered result alone: they gave the others as well.
type EGraphDebugResultTerm struct {
	SharedResultID  uint64                       `json:"shared_result_id"`
	TermID          uint64                       `json:"term_id"`
	InputProvenance []EGraphDebugInputProvenance `json:"input_provenance,omitempty"`
}

type EGraphDebugDigestMapping struct {
	Digest    string `json:"digest"`
	EqClassID uint64 `json:"eq_class_id"`
}

type EGraphDebugEqClass struct {
	EqClassID uint64   `json:"eq_class_id"`
	Digests   []string `json:"digests"`
}

type CacheDebugOngoingCall struct {
	CallKey        string `json:"call_key"`
	ConcurrencyKey string `json:"concurrency_key,omitempty"`
	// Session is the one session whose callers join the run, for the run a caller
	// of another session made to run its call itself.
	Session string `json:"session,omitempty"`
	// ProducerSession started the run. Shared is whether the run takes callers
	// of other sessions, and ForeignWaiters how many of them wait on it.
	ProducerSession string `json:"producer_session,omitempty"`
	Shared          bool   `json:"shared,omitempty"`
	ForeignWaiters  int    `json:"foreign_waiters,omitempty"`
	Waiters         int    `json:"waiters"`
	IsPersistable   bool   `json:"is_persistable"`
	TTLSeconds      int64  `json:"ttl_seconds,omitempty"`
	Completed       bool   `json:"completed"`
	Error           string `json:"error,omitempty"`
}

type CacheDebugArbitraryCall struct {
	CallKey           string `json:"call_key"`
	Waiters           int    `json:"waiters"`
	OwnerSessionCount int    `json:"owner_session_count"`
	Completed         bool   `json:"completed"`
	HasValue          bool   `json:"has_value"`
	ValueType         string `json:"value_type,omitempty"`
	Error             string `json:"error,omitempty"`
}

type CacheDebugSessionResults struct {
	SessionID       string   `json:"session_id"`
	SharedResultIDs []uint64 `json:"shared_result_ids"`
}

type metadataPruneContextKey struct{}

func withMetadataPruneContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, metadataPruneContextKey{}, struct{}{})
}

func isMetadataPruneContext(ctx context.Context) bool {
	_, ok := ctx.Value(metadataPruneContextKey{}).(struct{})
	return ok
}

func newTraceBootID() string {
	if bootID := os.Getenv("_DAGGER_EGRAPH_BOOT_ID"); bootID != "" {
		return bootID
	}
	return fmt.Sprintf("boot-%d", time.Now().UnixNano())
}

func debugResultCallSummary(frame *ResultCall) (field string, kind string, typeName string) {
	if frame == nil {
		return "", "", ""
	}
	kind = string(frame.Kind)
	if resolvedField, err := resultCallIdentityField(frame); err == nil {
		field = resolvedField
	}
	if frame.Type != nil {
		typeName = frame.Type.NamedType
	}
	return field, kind, typeName
}

func (c *Cache) debugSessionResultsSnapshot() []CacheDebugSessionResults {
	if c == nil {
		return nil
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	// A session holds what any of its owner scopes does.
	bySession := map[string]map[sharedResultID]struct{}{}
	c.eachSessionResultEdgesLocked(func(sessionID, _ string, resultIDs map[sharedResultID]struct{}) bool {
		if len(resultIDs) == 0 {
			return true
		}
		held := bySession[sessionID]
		if held == nil {
			held = make(map[sharedResultID]struct{}, len(resultIDs))
			bySession[sessionID] = held
		}
		for resultID := range resultIDs {
			held[resultID] = struct{}{}
		}
		return true
	})
	if len(bySession) == 0 {
		return nil
	}
	sessionIDs := slices.Sorted(maps.Keys(bySession))
	out := make([]CacheDebugSessionResults, 0, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		resultIDs := bySession[sessionID]
		sharedResultIDs := make([]uint64, 0, len(resultIDs))
		for resultID := range resultIDs {
			sharedResultIDs = append(sharedResultIDs, uint64(resultID))
		}
		slices.Sort(sharedResultIDs)
		out = append(out, CacheDebugSessionResults{
			SessionID:       sessionID,
			SharedResultIDs: sharedResultIDs,
		})
	}
	return out
}

// CacheDebugSessionOwnership counts what one session holds in the cache: a
// cheap summary of the tables that grow with a session's work.
type CacheDebugSessionOwnership struct {
	SessionID string `json:"session_id"`
	// StartedAt is when the cache first saw the session: its first
	// operation on the cache.
	StartedAt time.Time `json:"started_at"`
	// Results is how many distinct results the session holds, through its
	// own scope or any owner scope.
	Results int `json:"results"`
	// SessionEdges is how many of them the session's own scope holds, and
	// ScopedEdges how many edges its OwnerScopes other scopes hold.
	SessionEdges int `json:"session_edges"`
	OwnerScopes  int `json:"owner_scopes"`
	ScopedEdges  int `json:"scoped_edges"`
	// InstallSpanResults is how many (scope, result) pairs have recorded
	// install spans, and InstallSpans how many spans they record in all.
	InstallSpanResults int `json:"install_span_results"`
	InstallSpans       int `json:"install_spans"`
	LazySpans          int `json:"lazy_spans"`
	LazyAnchors        int `json:"lazy_anchors"`
	// InlineCallEntries is how many of the results the session holds have
	// a frame that names a call inline, and InlineFrames and
	// InlineFrameBytes what those hold for such calls
	// (CacheDebugInlineCalls.Frames, FrameBytes). They count the results
	// the session holds itself, and not what those depend on.
	InlineCallEntries int   `json:"inline_call_entries"`
	InlineFrames      int   `json:"inline_frames"`
	InlineFrameBytes  int64 `json:"inline_frame_bytes"`
	// HeldEstimatedBytes is the cache's estimate of what the Results hold,
	// in the units of CacheDebugFreedCount (estimate). It counts the
	// results the session holds itself, not what those depend on.
	HeldEstimatedBytes int64 `json:"held_estimated_bytes"`
	// PeakEdges is the most edges (SessionEdges + ScopedEdges) the session
	// held at once (exact). A result two of its scopes hold is two edges,
	// so its Results peaked at no more than this.
	PeakEdges int `json:"peak_edges"`
	// OwnerScopesReleased is how many of its owner scopes were released
	// and OwnerScopeEdgesReleased how many edges they dropped (exact);
	// FreedByScopeRelease is what left the cache for those releases, the
	// dependencies they left unowned included.
	OwnerScopesReleased     int                  `json:"owner_scopes_released"`
	OwnerScopeEdgesReleased int                  `json:"owner_scope_edges_released"`
	FreedByScopeRelease     CacheDebugFreedCount `json:"freed_by_scope_release"`
	// OwnerScopeList lists the OwnerScopes holding the most edges, at most
	// maxListedOwnerScopes of them, and OwnerScopesNotListed counts the
	// rest.
	OwnerScopeList       []CacheDebugOwnerScope `json:"owner_scope_list,omitempty"`
	OwnerScopesNotListed int                    `json:"owner_scopes_not_listed,omitempty"`
}

// CacheDebugOwnership is the /debug/dagql/ownership snapshot.
type CacheDebugOwnership struct {
	// Results is how many results the cache holds in all, whoever holds
	// them.
	Results int `json:"results"`
	// InlineCalls counts the frames the cache's entries hold for the calls
	// their frames name inline, whoever holds the entries.
	InlineCalls CacheDebugInlineCalls        `json:"inline_calls"`
	Sessions    []CacheDebugSessionOwnership `json:"sessions"`
	// Freed is what left the cache since the engine started, by what
	// removed it. A session that ended is in it, and no longer in
	// Sessions.
	Freed CacheDebugFreed `json:"freed"`
	// MetadataEstimate is the cache's estimate of its memory now, and
	// MetadataPrunes what the prunes of that estimate did.
	MetadataEstimate CacheDebugMetadataEstimate `json:"metadata_estimate"`
	MetadataPrunes   CacheDebugMetadataPrunes   `json:"metadata_prunes"`
	// RetainedSaves is what the retained store's saves did, absent for a
	// cache without one (WithCrashRecovery).
	RetainedSaves *CacheDebugRetainedSaves `json:"retained_saves,omitempty"`
	// ClaimSites is where sessions claimed under their own scope while
	// counting is on (SetClaimSites), and absent while it is off.
	ClaimSites *CacheDebugClaimSites `json:"session_claim_sites,omitempty"`
}

// CacheDebugInlineCalls counts the frames the cache's entries hold for the
// calls their frames name inline (ResultCallRef.Call): the calls of inputs
// that have no result, such as an argument its field takes by lazy reference,
// given as a recipe. An entry's frame holds the frames of such a call itself,
// and the cache's estimate of its metadata (CacheMetadataEstimate) counts no
// frame. This is a measure of its own, taken when it is asked for: nothing
// keeps it, and nothing prunes by it.
//
// It counts the frames entries hold decoded. A blob-backed cache's entry
// that holds its frame in its stored body is not counted.
type CacheDebugInlineCalls struct {
	// Entries is how many entries have a frame that names a call inline.
	Entries int `json:"entries"`
	// Frames is how many frames those entries hold for the calls they
	// name inline, and the calls those name inline in turn. A frame counts
	// once for an entry, however many paths lead to it from the entry's
	// frame, and once for each entry that holds it.
	Frames int `json:"frames"`
	// DistinctFrames is how many frames those are, each counted once: as
	// many as Frames when no two entries hold the same frame.
	DistinctFrames int `json:"distinct_frames"`
	// DistinctRecipes is how many recipe digests the distinct frames
	// have: how many frames entries would hold if they shared the frames
	// of a call. FramesWithoutRecipe is how many of the distinct frames
	// are not among them, as their recipe digest could not be derived.
	DistinctRecipes     int `json:"distinct_recipes"`
	FramesWithoutRecipe int `json:"frames_without_recipe"`
	// FrameBytes approximates the memory the Frames take
	// (ResultCall.heldBytes), a frame two entries hold counted for each.
	FrameBytes int64 `json:"frame_bytes"`
}

// debugEntryInlineCalls is what one entry holds for the calls its frame
// names inline (CacheDebugInlineCalls.Frames, FrameBytes).
type debugEntryInlineCalls struct {
	frames int
	bytes  int64
}

// debugInlineCallWalk counts the frames of the calls that entries' frames
// name inline. It only reads the frames, and reads the cache where it
// derives the recipe digest of a frame that names a result: it is used with
// no lock held.
type debugInlineCallWalk struct {
	c      *Cache
	counts CacheDebugInlineCalls
	// bytes is what each distinct frame takes (ResultCall.heldBytes).
	bytes   map[*ResultCall]int64
	recipes map[digest.Digest]struct{}
	// inEntry is the frames counted for the entry being walked.
	inEntry map[*ResultCall]struct{}
}

// entry counts what the entry whose frame is frame holds for the calls the
// frame names inline, and whether it names any. An entry that names none
// costs a walk of its arguments.
func (walk *debugInlineCallWalk) entry(frame *ResultCall) (debugEntryInlineCalls, bool) {
	if frame == nil || frame.inlineCalls(func(*ResultCall, *ResultCallLiteral) bool { return false }) {
		return debugEntryInlineCalls{}, false
	}
	if walk.bytes == nil {
		walk.bytes = map[*ResultCall]int64{}
		walk.recipes = map[digest.Digest]struct{}{}
		walk.inEntry = map[*ResultCall]struct{}{}
	}
	clear(walk.inEntry)
	var held debugEntryInlineCalls
	walk.inputs(frame, &held)
	walk.counts.Entries++
	walk.counts.Frames += held.frames
	walk.counts.FrameBytes += held.bytes
	return held, true
}

// inputs adds to held the frames of the calls frame names inline that the
// entry being walked has not counted yet, and not frame.
func (walk *debugInlineCallWalk) inputs(frame *ResultCall, held *debugEntryInlineCalls) {
	frame.inlineCalls(func(named *ResultCall, _ *ResultCallLiteral) bool {
		if _, counted := walk.inEntry[named]; counted {
			return true
		}
		walk.inEntry[named] = struct{}{}
		size, known := walk.bytes[named]
		if !known {
			size = named.heldBytes()
			walk.bytes[named] = size
			walk.counts.DistinctFrames++
			// The frame memoizes the digest, as it does for any that asks:
			// a frame that names no result derives it from its own frames,
			// and reads nothing of the cache.
			if recipe, err := named.deriveRecipeDigest(walk.c); err == nil {
				walk.recipes[recipe] = struct{}{}
			} else {
				walk.counts.FramesWithoutRecipe++
			}
		}
		held.frames++
		held.bytes += size
		walk.inputs(named, held)
		return true
	})
}

// heldBytes approximates the memory frame takes without the calls it names
// inline: the sizes of its own struct and of those of its type, module,
// references, arguments and literals, and the lengths of their strings and
// bytes. It is approximate: it counts a slice by its length and a string for
// every frame that holds it, and leaves out what the allocator rounds up and
// the digests the frame memoizes.
func (frame *ResultCall) heldBytes() int64 {
	const (
		pointer = unsafe.Sizeof(uintptr(0))
		ref     = unsafe.Sizeof(ResultCallRef{})
	)
	n := unsafe.Sizeof(ResultCall{}) + uintptr(len(frame.Kind)+len(frame.Field)+len(frame.SyntheticOp)+len(frame.View)+len(frame.Recipe))
	for typ := frame.Type; typ != nil; typ = typ.Elem {
		n += unsafe.Sizeof(*typ) + uintptr(len(typ.NamedType))
	}
	for _, effect := range frame.EffectIDs {
		n += unsafe.Sizeof(effect) + uintptr(len(effect))
	}
	for _, extra := range frame.ExtraDigests {
		n += unsafe.Sizeof(extra) + uintptr(len(extra.Digest)+len(extra.Label))
	}
	if frame.Receiver != nil {
		n += ref
	}
	if mod := frame.Module; mod != nil {
		n += unsafe.Sizeof(*mod) + uintptr(len(mod.Name)+len(mod.Ref)+len(mod.Pin))
		if mod.ResultRef != nil {
			n += ref
		}
	}
	if carried := frame.ContentPreferred; carried != nil {
		n += unsafe.Sizeof(*carried) + uintptr(len(carried.Recipe)+len(carried.Digest))
	}
	var literal func(lit *ResultCallLiteral)
	args := func(args []*ResultCallArg) {
		for _, arg := range args {
			n += pointer
			if arg != nil {
				n += unsafe.Sizeof(*arg) + uintptr(len(arg.Name))
				literal(arg.Value)
			}
		}
	}
	literal = func(lit *ResultCallLiteral) {
		if lit == nil {
			return
		}
		n += unsafe.Sizeof(*lit) + uintptr(len(lit.StringValue)+len(lit.BytesValue)+len(lit.EnumValue)+
			len(lit.DigestedStringValue)+len(lit.DigestedStringDigest))
		if lit.ResultRef != nil {
			n += ref
		}
		for _, item := range lit.ListItems {
			n += pointer
			literal(item)
		}
		args(lit.ObjectFields)
	}
	args(frame.Args)
	args(frame.ImplicitInputs)
	return int64(n)
}

// DebugOwnership counts what each live session holds, and the frames the
// cache's entries hold for the calls their frames name inline.
func (c *Cache) DebugOwnership() CacheDebugOwnership {
	if c == nil {
		return CacheDebugOwnership{}
	}
	external := c.readExternalBytes()
	read := c.readGraphAs(workOther)
	total := len(c.resultsByID)
	estimate := c.cacheMetadataEstimateLocked(external)
	// Each entry's frame is read here and walked once the lock is let go:
	// a frame is replaced, never changed in place (entryFrame).
	type decodedFrame struct {
		id    sharedResultID
		frame *ResultCall
	}
	frames := make([]decodedFrame, 0, total)
	// payloads holds the entries' payload sizes, for the sessions'
	// HeldEstimatedBytes: those of the few that have one.
	payloads := map[sharedResultID]int64{}
	for id, res := range c.resultsByID {
		if frame := res.loadResultCall(); frame != nil {
			frames = append(frames, decodedFrame{id: id, frame: frame})
		}
		if payload := res.payloadBytes.Load(); payload != 0 {
			payloads[id] = payload
		}
	}
	read.Unlock()
	walk := debugInlineCallWalk{c: c}
	inlineByEntry := map[sharedResultID]debugEntryInlineCalls{}
	for _, entry := range frames {
		if held, names := walk.entry(entry.frame); names {
			inlineByEntry[entry.id] = held
		}
	}
	walk.counts.DistinctRecipes = len(walk.recipes)

	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	bySession := map[string]*CacheDebugSessionOwnership{}
	session := func(sessionID string) *CacheDebugSessionOwnership {
		s := bySession[sessionID]
		if s == nil {
			s = &CacheDebugSessionOwnership{SessionID: sessionID}
			bySession[sessionID] = s
		}
		return s
	}
	distinct := map[string]map[sharedResultID]struct{}{}
	c.eachSessionResultEdgesLocked(func(sessionID, scope string, resultIDs map[sharedResultID]struct{}) bool {
		s := session(sessionID)
		if scope == "" {
			s.SessionEdges += len(resultIDs)
		} else {
			s.OwnerScopes++
			s.ScopedEdges += len(resultIDs)
		}
		held := distinct[sessionID]
		if held == nil {
			held = make(map[sharedResultID]struct{}, len(resultIDs))
			distinct[sessionID] = held
		}
		for resultID := range resultIDs {
			held[resultID] = struct{}{}
		}
		return true
	})
	for sessionID, held := range distinct {
		s := session(sessionID)
		s.Results = len(held)
		s.HeldEstimatedBytes = cacheMetadataResultEstimatedBytes * int64(len(held))
		for resultID := range held {
			s.HeldEstimatedBytes += payloads[resultID]
		}
		if len(inlineByEntry) == 0 {
			continue
		}
		for resultID := range held {
			if inline, names := inlineByEntry[resultID]; names {
				s.InlineCallEntries++
				s.InlineFrames += inline.frames
				s.InlineFrameBytes += inline.bytes
			}
		}
	}
	for sessionID, byScope := range c.sessionResultInstallSpans {
		s := session(sessionID)
		for _, byResult := range byScope {
			s.InstallSpanResults += len(byResult)
			for _, installs := range byResult {
				for range installs.all {
					s.InstallSpans++
				}
			}
		}
	}
	for sessionID, spans := range c.sessionLazySpansBySession {
		session(sessionID).LazySpans = len(spans)
	}
	for sessionID, anchors := range c.sessionLazyAnchors {
		session(sessionID).LazyAnchors = len(anchors)
	}
	for sessionID, s := range bySession {
		s.OwnerScopeList, s.OwnerScopesNotListed = c.debugOwnerScopesLocked(sessionID)
		if state, ok := c.sessionLifecycles.Load(sessionID); ok {
			stats := &state.(*cacheSessionLifecycle).stats
			s.StartedAt = stats.startedAt
			s.PeakEdges = stats.peakEdges
			s.OwnerScopesReleased = stats.scopesReleased
			s.OwnerScopeEdgesReleased = stats.scopeEdgesReleased
			s.FreedByScopeRelease = stats.freedByScopeRelease.load()
		}
	}
	out := CacheDebugOwnership{
		Results:          total,
		InlineCalls:      walk.counts,
		Sessions:         make([]CacheDebugSessionOwnership, 0, len(bySession)),
		Freed:            c.debugFreed(),
		MetadataEstimate: debugMetadataEstimate(estimate),
		MetadataPrunes:   c.debugMetadataPrunes(),
		RetainedSaves:    c.debugRetainedSaves(),
		ClaimSites:       c.debugClaimSites(),
	}
	for _, sessionID := range slices.Sorted(maps.Keys(bySession)) {
		out.Sessions = append(out.Sessions, *bySession[sessionID])
	}
	return out
}

func (c *Cache) nextTraceSeq() uint64 {
	return atomic.AddUint64(&c.traceSeq, 1)
}

func (c *Cache) nextImportRunID() string {
	return fmt.Sprintf("import-run-%d", atomic.AddUint64(&c.traceImportRuns, 1))
}

func (c *Cache) traceEnabled() bool {
	return debugEGraphTrace && c != nil
}

func TraceEGraphDebug(ctx context.Context, event string, args ...any) {
	if !debugEGraphTrace {
		return
	}
	cache, err := EngineCache(ctx)
	if err != nil || cache == nil {
		return
	}
	cache.trace(ctx, event, args...)
}

func (c *Cache) trace(ctx context.Context, event string, args ...any) {
	if !c.traceEnabled() {
		return
	}
	base := []any{
		"trace_format_version", egraphTraceFormatV1,
		"boot_id", c.traceBootID,
		"seq", c.nextTraceSeq(),
		"event", event,
	}
	if md, err := engine.ClientMetadataFromContext(ctx); err == nil {
		base = append(base,
			"client_id", md.ClientID,
			"session_id", md.SessionID,
		)
	}
	if call := CurrentCall(ctx); call != nil {
		base = append(base, "call_kind", call.Kind)
		if field, err := resultCallIdentityField(call); err == nil {
			base = append(base, "call_field", field)
		}
	}
	base = append(base, args...)
	slog.InfoContext(ctx, egraphTraceMessageName, base...)
}

func (c *Cache) traceLazy(ctx context.Context, event string, build func() []any) {
	if !c.traceEnabled() || isMetadataPruneContext(ctx) {
		return
	}
	c.trace(ctx, event, build()...)
}

func (c *Cache) traceMetadataPruneStarted(ctx context.Context, maximumBytes, targetBytes int64) {
	if !c.traceEnabled() {
		return
	}
	c.trace(ctx, "metadata_prune_started",
		"phase", "metadata_prune",
		"maximum_estimated_bytes", maximumBytes,
		"target_estimated_bytes", targetBytes,
	)
}

func (c *Cache) traceMetadataPruneFinished(ctx context.Context, report CacheMetadataPruneReport, err error) {
	if !c.traceEnabled() {
		return
	}
	args := []any{
		"phase", "metadata_prune",
		"triggered", report.Triggered,
		"maximum_estimated_bytes", report.MaximumEstimatedBytes,
		"target_estimated_bytes", report.TargetEstimatedBytes,
		"before_estimated_bytes", report.Before.EstimatedBytes,
		"before_external_bytes", report.Before.ExternalBytes,
		"after_prune_estimated_bytes", report.AfterPrune.EstimatedBytes,
		"after_prune_external_bytes", report.AfterPrune.ExternalBytes,
		"candidate_count", report.CandidateCount,
		"removable_bytes", report.RemovableBytes,
		"planned_root_count", report.PlannedRootCount,
		"simulated_collected_result_count", report.SimulatedCollectedResultCount,
		"simulated_structural_bytes", report.SimulatedStructuralBytes,
		"removed_persisted_root_count", report.RemovedPersistedRootCount,
		"graph_rebuild_maps", report.GraphRebuild.Maps,
		"graph_rebuild_entries", report.GraphRebuild.Entries,
		"graph_rebuild_duration", report.GraphRebuild.Duration,
		"graph_rebuild_longest_hold", report.GraphRebuild.LongestHold,
		"snapshot_gc_attempted", report.SnapshotGCAttempted,
		"snapshot_gc_succeeded", report.SnapshotGCSucceeded,
		"duration", report.Duration,
	}
	if err != nil {
		args = append(args, "error", err.Error())
	}
	c.trace(ctx, "metadata_prune_finished", args...)
}

// traceGraphMapsRebuilt records a prune's rebuild of the graph's maps: the
// totals, and for each map it replaced, its entries and how long the graph
// lock was held to do it.
func (c *Cache) traceGraphMapsRebuilt(ctx context.Context, report GraphMapRebuild, rebuilt []string) {
	if !c.traceEnabled() {
		return
	}
	c.trace(ctx, "graph_maps_rebuilt",
		"phase", "prune",
		"maps", report.Maps,
		"entries", report.Entries,
		"duration", report.Duration,
		"longest_hold", report.LongestHold,
		"rebuilt", rebuilt)
}

func (c *Cache) tracePersistStoreWipedSchemaMismatch(ctx context.Context, expected, actual string) {
	c.traceLazy(ctx, "persist_store_wiped_schema_mismatch", func() []any {
		return []any{"phase", "startup", "expected_schema_version", expected, "actual_schema_version", actual}
	})
}

func (c *Cache) tracePersistStoreWipedUncleanShutdown(ctx context.Context, cleanShutdown string) {
	c.traceLazy(ctx, "persist_store_wiped_unclean_shutdown", func() []any {
		return []any{"phase", "startup", "clean_shutdown", cleanShutdown}
	})
}

func (c *Cache) tracePersistStoreWipedImportFailure(ctx context.Context, err error) {
	c.traceLazy(ctx, "persist_store_wiped_import_failure", func() []any {
		return []any{"phase", "startup", "error", err.Error()}
	})
}

func (c *Cache) tracePruneCandidateSkipped(ctx context.Context, policyIndex int, reason string, res pruneSnapshotResult) {
	c.traceLazy(ctx, "prune_candidate_skipped", func() []any {
		return []any{
			"phase", "prune",
			"policy_index", policyIndex,
			"reason", reason,
			"shared_result_id", res.resultID,
			"record_type", res.entry.RecordType,
			"description", res.entry.Description,
			"usage_identities", res.usageIdentities,
			"incoming_ownership_count", res.incomingCount,
			"has_persisted_edge", res.hasPersistedEdge,
			"persisted_edge_unpruneable", res.persistedEdgeUnpruneable,
			"expires_at_unix", res.expiresAtUnix,
			"created_time_unix_nano", res.entry.CreatedTimeUnixNano,
			"most_recent_use_time_unix_nano", res.entry.MostRecentUseTimeUnixNano,
			"size_bytes", res.entry.SizeBytes,
			"dep_count", len(res.deps),
			"actively_used", res.entry.ActivelyUsed,
		}
	})
}

func (c *Cache) tracePruneCandidateSelected(ctx context.Context, policyIndex int, candidate pruneCandidate, res pruneSnapshotResult, reclaimBytes int64) {
	c.traceLazy(ctx, "prune_candidate_selected", func() []any {
		return []any{
			"phase", "prune",
			"policy_index", policyIndex,
			"shared_result_id", candidate.resultID,
			"record_type", res.entry.RecordType,
			"description", res.entry.Description,
			"usage_identities", res.usageIdentities,
			"incoming_ownership_count", res.incomingCount,
			"has_persisted_edge", res.hasPersistedEdge,
			"persisted_edge_unpruneable", res.persistedEdgeUnpruneable,
			"expires_at_unix", candidate.expiresAtUnix,
			"created_time_unix_nano", res.entry.CreatedTimeUnixNano,
			"most_recent_use_time_unix_nano", res.entry.MostRecentUseTimeUnixNano,
			"size_bytes", res.entry.SizeBytes,
			"dep_count", len(res.deps),
			"reclaim_bytes", reclaimBytes,
			"actively_used", res.entry.ActivelyUsed,
		}
	})
}

func (c *Cache) tracePrunePersistedEdgeRemoved(ctx context.Context, policyIndex int, candidate pruneCandidate, res pruneSnapshotResult, reclaimBytes int64) {
	c.traceLazy(ctx, "prune_persisted_edge_removed", func() []any {
		return []any{
			"phase", "prune",
			"policy_index", policyIndex,
			"shared_result_id", candidate.resultID,
			"record_type", res.entry.RecordType,
			"description", res.entry.Description,
			"usage_identities", res.usageIdentities,
			"incoming_ownership_count", res.incomingCount,
			"has_persisted_edge", res.hasPersistedEdge,
			"persisted_edge_unpruneable", res.persistedEdgeUnpruneable,
			"expires_at_unix", candidate.expiresAtUnix,
			"created_time_unix_nano", res.entry.CreatedTimeUnixNano,
			"most_recent_use_time_unix_nano", res.entry.MostRecentUseTimeUnixNano,
			"size_bytes", res.entry.SizeBytes,
			"dep_count", len(res.deps),
			"reclaim_bytes", reclaimBytes,
			"actively_used", res.entry.ActivelyUsed,
		}
	})
}

func (c *Cache) traceRefReleased(ctx context.Context, res *sharedResult, ownershipCount int64) {
	c.traceLazy(ctx, "ref_released", func() []any {
		return []any{"phase", "runtime", "shared_result_id", res.id, "incoming_ownership_count", ownershipCount}
	})
}

func (c *Cache) traceRefUnderflow(ctx context.Context, res *sharedResult, ownershipCount int64) {
	c.traceLazy(ctx, "ref_underflow", func() []any {
		state := res.loadPayloadState()
		payloadState := "uninitialized"
		switch {
		case res == nil:
			payloadState = "unknown"
		case state.persistedEnvelope != nil && !state.hasValue:
			payloadState = "imported_lazy_envelope"
		case state.hasValue && state.self == nil:
			payloadState = "nil"
		case state.hasValue:
			payloadState = "materialized"
		}
		args := []any{
			"phase", "runtime",
			"shared_result_id", res.id,
			"incoming_ownership_count", ownershipCount,
			"record_type", handleString(res.recordType),
			"description", handleString(res.description),
			"payload_state", payloadState,
		}
		if state.self != nil {
			args = append(args, "type_name", fmt.Sprintf("%T", state.self))
		}
		args = append(args, "stack", string(debug.Stack()))
		return args
	})
}

func (c *Cache) traceRefAcquired(ctx context.Context, res *sharedResult, ownershipCount int64) {
	c.traceLazy(ctx, "ref_acquired", func() []any {
		return []any{"phase", "runtime", "shared_result_id", res.id, "incoming_ownership_count", ownershipCount}
	})
}

func (c *Cache) traceSessionResultTracked(ctx context.Context, sessionID string, res AnyResult, hitCache bool, trackedCount int) {
	c.traceLazy(ctx, "session_result_tracked", func() []any {
		shared := res.cacheSharedResult()
		args := []any{
			"phase", "runtime",
			"session_id", sessionID,
			"hit_cache", hitCache,
			"tracked_count", trackedCount,
		}
		if shared != nil {
			args = append(args,
				"shared_result_id", shared.id,
				"incoming_ownership_count", shared.incomingOwnershipCount.Load(),
				"record_type", handleString(shared.recordType),
				"description", handleString(shared.description),
				"dep_count", len(shared.deps),
			)
			if frame := shared.loadResultCall(); frame != nil {
				field, kind, typeName := debugResultCallSummary(frame)
				args = append(args,
					"has_result_call", true,
					"result_call_field", field,
					"result_call_kind", kind,
					"result_call_type", typeName,
				)
			} else {
				args = append(args, "has_result_call", false)
			}
		}
		return args
	})
}

func (c *Cache) traceSessionResultReleasing(ctx context.Context, sessionID string, res AnyResult, reason string, releaseIndex, totalTracked int) {
	c.traceLazy(ctx, "session_result_releasing", func() []any {
		shared := res.cacheSharedResult()
		args := []any{
			"phase", "runtime",
			"reason", reason,
			"session_id", sessionID,
			"release_index", releaseIndex,
			"total_tracked", totalTracked,
		}
		if shared != nil {
			args = append(args,
				"shared_result_id", shared.id,
				"incoming_ownership_count", shared.incomingOwnershipCount.Load(),
				"record_type", handleString(shared.recordType),
				"description", handleString(shared.description),
				"dep_count", len(shared.deps),
			)
			if frame := shared.loadResultCall(); frame != nil {
				field, kind, typeName := debugResultCallSummary(frame)
				args = append(args,
					"has_result_call", true,
					"result_call_field", field,
					"result_call_kind", kind,
					"result_call_type", typeName,
				)
			} else {
				args = append(args, "has_result_call", false)
			}
		}
		return args
	})
}

func (c *Cache) traceExplicitDepAdded(ctx context.Context, resID, depID sharedResultID, reason string) {
	c.traceLazy(ctx, "explicit_dep_added", func() []any {
		return []any{"phase", "runtime", "shared_result_id", resID, "dep_shared_result_id", depID, "reason", reason}
	})
}

func (c *Cache) traceResultCallDepAdded(ctx context.Context, resID, depID sharedResultID, path string) {
	c.traceLazy(ctx, "result_call_dep_added", func() []any {
		return []any{"phase", "runtime", "shared_result_id", resID, "dep_shared_result_id", depID, "path", path}
	})
}

func (c *Cache) traceDependencyRemoved(ctx context.Context, resID, depID sharedResultID, reason string) {
	c.traceLazy(ctx, "dependency_removed", func() []any {
		return []any{"phase", "runtime", "shared_result_id", resID, "dep_shared_result_id", depID, "reason", reason}
	})
}

func (c *Cache) traceTeachContentDigest(ctx context.Context, res *sharedResult, oldContentDigest, newContentDigest, requestDigest, requestSelf string, requestInputs []digest.Digest, frame *ResultCall) {
	c.traceLazy(ctx, "teach_content_digest", func() []any {
		args := []any{
			"phase", "runtime",
			"shared_result_id", res.id,
			"record_type", handleString(res.recordType),
			"description", handleString(res.description),
			"old_content_digest", oldContentDigest,
			"new_content_digest", newContentDigest,
			"request_digest", requestDigest,
			"request_self_digest", requestSelf,
			"request_input_digests", requestInputs,
		}
		if frame != nil {
			field, kind, typeName := debugResultCallSummary(frame)
			args = append(args,
				"result_call_field", field,
				"result_call_kind", kind,
				"result_call_type", typeName,
			)
			if len(frame.ExtraDigests) > 0 {
				extras := make([]string, 0, len(frame.ExtraDigests))
				for _, extra := range frame.ExtraDigests {
					label := extra.Label
					if label == "" {
						label = "unlabeled"
					}
					extras = append(extras, fmt.Sprintf("%s=%s", label, extra.Digest))
				}
				slices.Sort(extras)
				args = append(args, "request_extra_digests", extras)
			}
		}
		return args
	})
}

func (c *Cache) traceTeachResultIdentity(ctx context.Context, res *sharedResult, requestFrame *ResultCall, taught *egraph.Call) {
	c.traceLazy(ctx, "teach_result_identity", func() []any {
		field, kind, typeName := debugResultCallSummary(requestFrame)
		return []any{
			"phase", "runtime",
			"shared_result_id", res.id,
			"record_type", handleString(res.recordType),
			"description", handleString(res.description),
			"eq_class_id", c.classOfEntryLocked(res.id),
			"request_digest", taught.Key,
			"request_self_digest", taught.Self,
			"request_inputs", taught.Inputs,
			"request_extra_digests", taught.Equal,
			"result_call_field", field,
			"result_call_kind", kind,
			"result_call_type", typeName,
		}
	})
}

func (c *Cache) traceLookupAttempt(ctx context.Context, requestDigest, selfDigest string, inputDigests []digest.Digest, persistable bool) {
	c.traceLazy(ctx, "lookup_attempt", func() []any {
		return []any{"phase", "runtime", "request_digest", requestDigest, "self_digest", selfDigest, "input_digests", inputDigests, "persistable", persistable}
	})
}

func (c *Cache) traceLookupMissNoMatch(ctx context.Context, requestDigest string, primaryLookupPossible bool, missingInputIndex int) {
	c.traceLazy(ctx, "lookup_miss_reason", func() []any {
		return []any{"phase", "runtime", "request_digest", requestDigest, "reason", "no_matching_result", "primary_lookup_possible", primaryLookupPossible, "missing_input_index", missingInputIndex}
	})
}

func (c *Cache) traceLookupHit(ctx context.Context, requestDigest string, res *sharedResult) {
	c.traceLazy(ctx, "lookup_hit", func() []any {
		return []any{"phase", "runtime", "request_digest", requestDigest, "shared_result_id", res.id}
	})
}

func (c *Cache) traceResultCreated(ctx context.Context, res *sharedResult) {
	c.traceLazy(ctx, "result_created", func() []any {
		return []any{"phase", "runtime", "shared_result_id", res.id, "record_type", handleString(res.recordType), "description", handleString(res.description)}
	})
}

func (c *Cache) tracePersistedPayloadImportedEager(ctx context.Context, importRunID string, resID sharedResultID, resultKey, payloadState string) {
	c.traceLazy(ctx, "persisted_payload_imported_eager", func() []any {
		return []any{"phase", "import", "import_run_id", importRunID, "shared_result_id", resID, "result_key", resultKey, "payload_state", payloadState}
	})
}

func (c *Cache) tracePersistedPayloadImportedLazy(ctx context.Context, importRunID string, resID sharedResultID, resultKey, payloadKind, typeName string) {
	c.traceLazy(ctx, "persisted_payload_imported_lazy", func() []any {
		return []any{"phase", "import", "import_run_id", importRunID, "shared_result_id", resID, "result_key", resultKey, "payload_kind", payloadKind, "type_name", typeName}
	})
}

func (c *Cache) traceImportResultLoaded(ctx context.Context, importRunID string, resID sharedResultID, frame *ResultCall) {
	c.traceLazy(ctx, "import_result_loaded", func() []any {
		field, _, typeName := debugResultCallSummary(frame)
		return []any{"phase", "import", "import_run_id", importRunID, "shared_result_id", resID, "result_call_field", field, "result_call_type", typeName}
	})
}

func (c *Cache) traceImportResultSnapshotLinkLoaded(ctx context.Context, importRunID string, resID sharedResultID, refKey, role, outputPath string) {
	c.traceLazy(ctx, "import_result_snapshot_link_loaded", func() []any {
		return []any{"phase", "import", "import_run_id", importRunID, "shared_result_id", resID, "ref_key", refKey, "role", role, "output_path", outputPath}
	})
}

func (c *Cache) traceImportResultDepLoaded(ctx context.Context, importRunID string, parentID sharedResultID, depID sharedResultID) {
	c.traceLazy(ctx, "import_result_dep_loaded", func() []any {
		return []any{"phase", "import", "import_run_id", importRunID, "shared_result_id", parentID, "dep_shared_result_id", depID}
	})
}

func (c *Cache) traceResultCallFrameUpdated(ctx context.Context, res *sharedResult, reason string, oldFrame, newFrame *ResultCall) {
	c.traceLazy(ctx, "result_call_frame_updated", func() []any {
		oldField, oldKind, oldType := debugResultCallSummary(oldFrame)
		newField, newKind, newType := debugResultCallSummary(newFrame)
		return []any{
			"phase", "runtime",
			"reason", reason,
			"shared_result_id", res.id,
			"record_type", handleString(res.recordType),
			"description", handleString(res.description),
			"incoming_ownership_count", res.incomingOwnershipCount.Load(),
			"dep_count", len(res.deps),
			"old_frame_present", oldFrame != nil,
			"old_frame_field", oldField,
			"old_frame_kind", oldKind,
			"old_frame_type", oldType,
			"new_frame_present", newFrame != nil,
			"new_frame_field", newField,
			"new_frame_kind", newKind,
			"new_frame_type", newType,
		}
	})
}

func (c *Cache) traceResultRemoved(ctx context.Context, res *sharedResult, oldFrame *ResultCall, depCount int) {
	c.traceLazy(ctx, "result_removed", func() []any {
		field, kind, typeName := debugResultCallSummary(oldFrame)
		return []any{
			"phase", "runtime",
			"shared_result_id", res.id,
			"record_type", handleString(res.recordType),
			"description", handleString(res.description),
			"incoming_ownership_count", res.incomingOwnershipCount.Load(),
			"dep_count", depCount,
			"had_result_call", oldFrame != nil,
			"result_call_field", field,
			"result_call_kind", kind,
			"result_call_type", typeName,
		}
	})
}

func (c *Cache) traceAttachResultReusedCacheBacked(ctx context.Context, sessionID string, shared *sharedResult) {
	c.traceLazy(ctx, "attach_result_reused_cache_backed", func() []any {
		frame := shared.loadResultCall()
		field, kind, typeName := debugResultCallSummary(frame)
		return []any{
			"phase", "runtime",
			"session_id", sessionID,
			"shared_result_id", shared.id,
			"record_type", handleString(shared.recordType),
			"description", handleString(shared.description),
			"incoming_ownership_count", shared.incomingOwnershipCount.Load(),
			"dep_count", len(shared.deps),
			"has_result_call", frame != nil,
			"result_call_field", field,
			"result_call_kind", kind,
			"result_call_type", typeName,
		}
	})
}

func (c *Cache) traceRecipeIDRebuildFailed(ctx context.Context, rootFrame *ResultCall, ref *ResultCallRef, reason string) {
	c.traceLazy(ctx, "recipe_id_rebuild_failed", func() []any {
		rootField, rootKind, rootType := debugResultCallSummary(rootFrame)
		args := []any{
			"phase", "runtime",
			"reason", reason,
			"root_call_field", rootField,
			"root_call_kind", rootKind,
			"root_call_type", rootType,
		}
		if ref == nil {
			return args
		}
		args = append(args, "failing_result_id", ref.ResultID)
		if ref.shared != nil {
			args = append(args,
				"ref_shared_present", true,
				"ref_shared_has_frame", ref.shared.loadResultCall() != nil,
			)
		} else {
			args = append(args, "ref_shared_present", false)
		}
		if c == nil {
			args = append(args, "cache_present", false)
			return args
		}
		read := c.readGraphAs(workOther)
		res := c.resultsByID[sharedResultID(ref.ResultID)]
		if res != nil {
			frame := res.loadResultCall()
			field, kind, typeName := debugResultCallSummary(frame)
			args = append(args,
				"cache_result_present", true,
				"cache_result_has_frame", frame != nil,
				"cache_result_record_type", handleString(res.recordType),
				"cache_result_description", handleString(res.description),
				"cache_result_incoming_ownership_count", res.incomingOwnershipCount.Load(),
				"cache_result_dep_count", len(res.deps),
				"cache_result_call_field", field,
				"cache_result_call_kind", kind,
				"cache_result_call_type", typeName,
			)
		} else {
			args = append(args, "cache_result_present", false)
		}
		read.Unlock()
		return args
	})
}

func (c *Cache) traceResultCallRefFromResultFailed(ctx context.Context, res AnyResult, reason string) {
	c.traceLazy(ctx, "result_call_ref_from_result_failed", func() []any {
		args := []any{
			"phase", "runtime",
			"reason", reason,
			"result_concrete_type", fmt.Sprintf("%T", res),
		}
		if res == nil {
			return args
		}
		if typ := res.Type(); typ != nil {
			args = append(args, "result_type_name", typ.NamedType)
		}
		shared := res.cacheSharedResult()
		if shared == nil {
			args = append(args, "shared_present", false)
			return args
		}
		args = append(args,
			"shared_present", true,
			"shared_result_id", shared.id,
			"shared_attached", shared.id != 0,
			"shared_has_frame", shared.loadResultCall() != nil,
		)
		if c == nil || shared.id == 0 {
			return args
		}
		read := c.readGraphAs(workOther)
		cacheRes := c.resultsByID[shared.id]
		if cacheRes != nil {
			frame := cacheRes.loadResultCall()
			field, kind, typeName := debugResultCallSummary(frame)
			args = append(args,
				"cache_result_present", true,
				"cache_result_has_frame", frame != nil,
				"cache_result_record_type", handleString(cacheRes.recordType),
				"cache_result_description", handleString(cacheRes.description),
				"cache_result_incoming_ownership_count", cacheRes.incomingOwnershipCount.Load(),
				"cache_result_dep_count", len(cacheRes.deps),
				"cache_result_call_field", field,
				"cache_result_call_kind", kind,
				"cache_result_call_type", typeName,
			)
		} else {
			args = append(args, "cache_result_present", false)
		}
		read.Unlock()
		return args
	})
}

func (c *Cache) tracePersistedPayloadDecodeFailed(ctx context.Context, res *sharedResult, env *PersistedResultEnvelope, err error) {
	c.traceLazy(ctx, "persisted_payload_decode_failed", func() []any {
		return []any{"phase", "runtime", "shared_result_id", res.id, "payload_kind", env.Kind, "type_name", env.TypeName, "error", err.Error()}
	})
}

func (c *Cache) tracePersistedPayloadDecoded(ctx context.Context, res *sharedResult, env *PersistedResultEnvelope) {
	c.traceLazy(ctx, "persisted_payload_decoded", func() []any {
		return []any{"phase", "runtime", "shared_result_id", res.id, "payload_kind", env.Kind, "type_name", env.TypeName}
	})
}

func (c *Cache) DebugEGraphSnapshot() *EGraphDebugSnapshot {
	read := c.readGraphAs(workOther)
	defer read.Unlock()

	snap := &EGraphDebugSnapshot{
		OfferOwners:        c.debugOfferOwnersLocked(),
		TraceFormatVersion: egraphTraceFormatV1,
		BootID:             c.traceBootID,
		CapturedAtSeq:      atomic.LoadUint64(&c.traceSeq),
		CapturedAtTime:     time.Now().UTC().Format(time.RFC3339Nano),
	}

	resultIDs := make([]sharedResultID, 0, len(c.resultsByID))
	for resultID := range c.resultsByID {
		resultIDs = append(resultIDs, resultID)
	}
	slices.Sort(resultIDs)
	for _, resultID := range resultIDs {
		res := c.resultsByID[resultID]
		if res == nil {
			continue
		}
		depIDs := make([]uint64, 0, len(res.deps))
		for _, depID := range res.deps {
			depIDs = append(depIDs, uint64(depID))
		}
		slices.Sort(depIDs)
		var outputEqIDs []uint64
		if class := c.classOfEntryLocked(resultID); class != 0 {
			outputEqIDs = []uint64{uint64(class)}
		}
		links := res.loadSnapshotOwnerLinks()
		slices.SortFunc(links, func(a, b PersistedSnapshotRefLink) int {
			switch {
			case a.RefKey < b.RefKey:
				return -1
			case a.RefKey > b.RefKey:
				return 1
			case a.Role < b.Role:
				return -1
			case a.Role > b.Role:
				return 1
			default:
				return 0
			}
		})
		state := res.loadPayloadState()
		typeName := sharedResultObjectTypeName(res, state)
		if typeName == "" && state.self != nil && state.self.Type() != nil {
			typeName = state.self.Type().Name()
		}

		payloadState := "uninitialized"
		switch {
		case state.persistedEnvelope != nil && !state.hasValue:
			payloadState = "imported_lazy_envelope"
		case state.hasValue && state.self == nil:
			payloadState = "nil"
		case state.hasValue:
			payloadState = "materialized"
		}

		snap.Results = append(snap.Results, EGraphDebugResult{
			SharedResultID:             uint64(res.id),
			OutputEqClassIDs:           outputEqIDs,
			RecordType:                 handleString(res.recordType),
			Description:                handleString(res.description),
			TypeName:                   typeName,
			IncomingOwnershipCount:     res.incomingOwnershipCount.Load(),
			HasValue:                   state.hasValue,
			PayloadState:               payloadState,
			HasPersistedEdge:           c.persistedEdgesByResult[res.id].resultID != 0,
			PersistedEdgeUnpruneable:   c.persistedEdgesByResult[res.id].unpruneable,
			PersistedEdgeExpiresAtUnix: c.persistedEdgesByResult[res.id].expiresAtUnix,
			Replacements:               res.replacements,
			Indexed:                    len(c.currentKeysLocked(res.id)) > 0,
			ExplicitDeps:               depIDs,
			HeldDependencyResults:      len(res.deps),
			SnapshotLinks:              links,
			FromImage:                  fromImageLocked(res),
		})
	}

	for term := range c.debugTermsLocked() {
		snap.Terms = append(snap.Terms, term)
	}
	termsOf := c.debugResultTermsLocked()
	for _, resultID := range resultIDs {
		snap.ResultTerms = append(snap.ResultTerms, termsOf[resultID]...)
	}
	snap.Digests, snap.EqClasses = c.debugClassesLocked()

	return snap
}

// debugTermsLocked yields the e-graph's terms, in number order. Requires
// egraphMu.
func (c *Cache) debugTermsLocked() iter.Seq[EGraphDebugTerm] {
	return func(yield func(EGraphDebugTerm) bool) {
		for id := range c.graph.AllTerms() {
			term, ok := c.graph.ReadTerm(id)
			if !ok {
				continue
			}
			inputs := make([]uint64, len(term.Inputs))
			for i, input := range term.Inputs {
				inputs[i] = uint64(input.Class)
			}
			if !yield(EGraphDebugTerm{
				TermID:     uint64(id),
				SelfDigest: term.Self.String(),
				InputEqIDs: inputs,
				TermDigest: termDigest(term),
				OutputEqID: uint64(term.Output),
			}) {
				return
			}
		}
	}
}

// debugResultTermsLocked are, for the lowest-numbered result of each class, the
// terms that gave the class, in number order. They gave the class's other
// results as well, for which they are not repeated: a class can have thousands
// of each. Requires egraphMu.
func (c *Cache) debugResultTermsLocked() map[sharedResultID][]EGraphDebugResultTerm {
	out := make(map[sharedResultID][]EGraphDebugResultTerm)
	for class := range c.graph.AllClasses() {
		var first sharedResultID
		for id := range c.entriesOfClassLocked(class) {
			if first == 0 || id < first {
				first = id
			}
		}
		if first == 0 {
			continue
		}
		for _, id := range slices.Sorted(c.graph.Terms(class)) {
			term, _ := c.graph.ReadTerm(id)
			provenance := make([]EGraphDebugInputProvenance, len(term.Inputs))
			for i, input := range term.Inputs {
				provenance[i].Kind = inputProvenance(input).String()
			}
			out[first] = append(out[first], EGraphDebugResultTerm{SharedResultID: uint64(first), TermID: uint64(id), InputProvenance: provenance})
		}
	}
	return out
}

// debugClassesLocked are the class of each digest, in the digests' order, and
// each class's digests, in number order. Requires egraphMu.
func (c *Cache) debugClassesLocked() (digests []EGraphDebugDigestMapping, classes []EGraphDebugEqClass) {
	for class := range c.graph.AllClasses() {
		members := slices.Sorted(c.digestsOfClassLocked(class))
		classes = append(classes, EGraphDebugEqClass{EqClassID: uint64(class), Digests: members})
		for _, dig := range members {
			digests = append(digests, EGraphDebugDigestMapping{Digest: dig, EqClassID: uint64(class)})
		}
	}
	slices.SortFunc(digests, func(a, b EGraphDebugDigestMapping) int { return cmp.Compare(a.Digest, b.Digest) })
	return digests, classes
}

type cacheDebugCallDigests struct {
	recipeDigest              string
	recipeDigestErr           string
	contentPreferredDigest    string
	contentPreferredDigestErr string
	inputDigests              []string
	inputDigestsErr           string
}

func (c *Cache) debugResultCallDigests() map[*ResultCall]cacheDebugCallDigests {
	read := c.readGraphAs(workOther)
	frames := make(map[*ResultCall]cacheDebugCallDigests, len(c.resultsByID))
	for _, res := range c.resultsByID {
		if frame := res.loadResultCall(); frame != nil {
			frames[frame] = cacheDebugCallDigests{}
		}
	}
	read.Unlock()

	// Digest reconstruction can acquire egraphMu, so it must finish before
	// the streamed snapshot holds that lock. These diagnostic observations
	// precede the graph capture; the map is keyed by the exact immutable frame.
	for frame := range frames {
		var observed cacheDebugCallDigests
		if dig, err := frame.deriveRecipeDigest(c); err == nil {
			observed.recipeDigest = dig.String()
		} else {
			observed.recipeDigestErr = err.Error()
		}
		if dig, err := frame.deriveContentPreferredDigest(c); err == nil {
			observed.contentPreferredDigest = dig.String()
		} else {
			observed.contentPreferredDigestErr = err.Error()
		}
		if digs, err := frame.inputs(c); err == nil {
			observed.inputDigests = make([]string, 0, len(digs))
			for _, dig := range digs {
				observed.inputDigests = append(observed.inputDigests, dig.String())
			}
		} else {
			observed.inputDigestsErr = err.Error()
		}
		frames[frame] = observed
	}
	return frames
}

// debugWarmCompleteParts reads every entry's complete parts from its current
// record. Reading them captures the record, which needs the graph lock free,
// so it runs before the streamed snapshot holds that lock; the snapshot reads
// them back only while that capture still describes the entry's value.
//
// A debug read never makes an entry collectible: it captures only owned
// rows, and adds no lasting ownership. If a concurrent release drops the last
// owner during its capture, the capture's normal cleanup may collect the
// entry, as any capture would. An entry nothing owns is not read: the
// snapshot reports its settled parts as partial.
func (c *Cache) debugWarmCompleteParts(ctx context.Context) {
	read := c.readGraphAs(workOther)
	rows := make([]*sharedResult, 0, len(c.resultsByID))
	for _, res := range c.resultsByID {
		if res.incomingOwnershipCount.Load() > 0 {
			rows = append(rows, res)
		}
	}
	read.Unlock()
	for _, res := range rows {
		c.completePartKeys(ctx, res)
	}
}

// debugPartsLocked is what the snapshot reports of res's parts and its Cloud
// holding. Requires egraphMu.
func debugPartsLocked(res *sharedResult) (complete []string, partial bool, offered []string, holding *CacheDebugCloudHolding) {
	complete, current := completePartKeysCoverageLocked(res)
	partial = !current
	for key := range res.partOffersLocked() {
		offered = append(offered, key)
	}
	slices.Sort(offered)
	if h := res.cloudHoldingLocked(); h != nil {
		holding = &CacheDebugCloudHolding{Number: h.number, Stored: !h.unstored, ExpiresAtUnix: h.expiresAtUnix}
	}
	return complete, partial, offered, holding
}

// WriteDebugCacheSnapshot writes the cache's debug snapshot to w. It holds the
// lock of the cache's in-flight calls (callsMu) and the graph for reading while
// it writes, so a profile records it as an op (dagql.debug_snapshot) with the
// hold as its child (dagql.debug_snapshot.held): the hold begins when the
// snapshot has callsMu, and its wait for the graph is a wait of the hold's, so
// that the calls that wait for callsMu meanwhile are told from the snapshot's
// own waits.
func (c *Cache) WriteDebugCacheSnapshot(w io.Writer) (rerr error) {
	ctx, op := wcprof.BeginOp(context.Background(), wcprof.OpKindInternal, "dagql.debug_snapshot", wcprof.OpOpts{})
	defer func() { op.EndErr(rerr) }()
	return c.writeDebugCacheSnapshot(ctx, w)
}

//nolint:gocyclo // intrinsically long state machine; refactoring would hurt clarity
func (c *Cache) writeDebugCacheSnapshot(ctx context.Context, w io.Writer) error {
	callDigests := c.debugResultCallDigests()
	c.debugWarmCompleteParts(context.Background())
	sessionResults := c.debugSessionResultsSnapshot()
	wcprof.Lock(ctx, &c.callsMu, callsMuIdent)
	// The hold starts with callsMu, so that the calls that queue behind it
	// while the snapshot waits for the graph are within it, and the wait for
	// the graph is a wait of the hold's own.
	heldCtx, heldOp := wcprof.BeginOp(ctx, wcprof.OpKindInternal, "dagql.debug_snapshot.held", wcprof.OpOpts{})
	readHold := c.readGraph(heldCtx, workOther)
	defer readHold.Unlock()
	defer c.callsMu.Unlock()
	defer heldOp.End(wcprof.OutcomeOK)

	bw := bufio.NewWriterSize(w, 128<<10)

	writeValue := func(v any) error {
		bs, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = bw.Write(bs)
		return err
	}

	topFieldCount := 0
	writeField := func(name string) error {
		if topFieldCount > 0 {
			if _, err := bw.WriteString(","); err != nil {
				return err
			}
		}
		topFieldCount++
		if err := writeValue(name); err != nil {
			return err
		}
		_, err := bw.WriteString(":")
		return err
	}

	writeArrayField := func(name string, writeElems func(func(any) error) error) error {
		if err := writeField(name); err != nil {
			return err
		}
		if _, err := bw.WriteString("["); err != nil {
			return err
		}
		elemCount := 0
		if err := writeElems(func(v any) error {
			if elemCount > 0 {
				if _, err := bw.WriteString(","); err != nil {
					return err
				}
			}
			elemCount++
			return writeValue(v)
		}); err != nil {
			return err
		}
		_, err := bw.WriteString("]")
		return err
	}

	if _, err := bw.WriteString("{"); err != nil {
		return err
	}
	if err := writeField("offer_owners"); err != nil {
		return err
	}
	if err := writeValue(c.debugOfferOwnersLocked()); err != nil {
		return err
	}
	if err := writeField("trace_format_version"); err != nil {
		return err
	}
	if err := writeValue(egraphTraceFormatV1); err != nil {
		return err
	}
	if err := writeField("boot_id"); err != nil {
		return err
	}
	if err := writeValue(c.traceBootID); err != nil {
		return err
	}
	if err := writeField("engine_instance"); err != nil {
		return err
	}
	if err := writeValue(c.engineInstanceID); err != nil {
		return err
	}
	if err := writeField("captured_at_seq"); err != nil {
		return err
	}
	if err := writeValue(atomic.LoadUint64(&c.traceSeq)); err != nil {
		return err
	}
	if err := writeField("captured_at_time"); err != nil {
		return err
	}
	if err := writeValue(time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if err := writeArrayField("session_results", func(writeElem func(any) error) error {
		for _, sessionResult := range sessionResults {
			if err := writeElem(sessionResult); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}

	resultIDs := make([]sharedResultID, 0, len(c.resultsByID))
	for resultID := range c.resultsByID {
		resultIDs = append(resultIDs, resultID)
	}
	slices.Sort(resultIDs)

	// The digests each result is posted under. Those of its class find it too.
	indexedDigestsByResult := make(map[sharedResultID][]string, len(resultIDs))
	resultsByIndexedDigest := make(map[string][]uint64, len(resultIDs))
	for _, resultID := range resultIDs {
		digests := c.digestsFindingEntryLocked(resultID)
		slices.Sort(digests)
		indexedDigestsByResult[resultID] = digests
		for _, dig := range digests {
			resultsByIndexedDigest[dig] = append(resultsByIndexedDigest[dig], uint64(resultID))
		}
	}
	termsOf := c.debugResultTermsLocked()

	if err := writeArrayField("results", func(writeElem func(any) error) error {
		for _, resultID := range resultIDs {
			res := c.resultsByID[resultID]
			if res == nil {
				continue
			}

			depIDs := make([]uint64, 0, len(res.deps))
			for _, depID := range res.deps {
				depIDs = append(depIDs, uint64(depID))
			}
			slices.Sort(depIDs)

			var outputEqIDs []uint64
			if class := c.classOfEntryLocked(resultID); class != 0 {
				outputEqIDs = []uint64{uint64(class)}
			}

			links := res.loadSnapshotOwnerLinks()
			slices.SortFunc(links, func(a, b PersistedSnapshotRefLink) int {
				switch {
				case a.RefKey < b.RefKey:
					return -1
				case a.RefKey > b.RefKey:
					return 1
				case a.Role < b.Role:
					return -1
				case a.Role > b.Role:
					return 1
				default:
					return 0
				}
			})
			state := res.loadPayloadState()
			typeName := sharedResultObjectTypeName(res, state)
			if typeName == "" && state.self != nil && state.self.Type() != nil {
				typeName = state.self.Type().Name()
			}

			payloadState := "uninitialized"
			switch {
			case state.persistedEnvelope != nil && !state.hasValue:
				payloadState = "imported_lazy_envelope"
			case state.hasValue && state.self == nil:
				payloadState = "nil"
			case state.hasValue:
				payloadState = "materialized"
			}

			frame := res.loadResultCall()
			observed, found := callDigests[frame]
			// Written as JSON, a call the frame names inline is written
			// once for every path to it (ResultCall.inlineCallBytes): a
			// frame a save would leave out for that is left out here too
			// (ResultCallTooLarge), and its digests still say what it is.
			writtenFrame := frame
			frameTooLarge := frame.inlineCallBytes(maxSavedInlineCallBytes) > maxSavedInlineCallBytes
			if frameTooLarge {
				writtenFrame = nil
			}
			if frame != nil && !found {
				// Do not reconstruct a new frame while holding egraphMu.
				const unavailable = "result call added or replaced during debug snapshot preparation"
				observed.recipeDigestErr = unavailable
				observed.contentPreferredDigestErr = unavailable
				observed.inputDigestsErr = unavailable
			}

			var assocTermIDs []uint64
			for _, term := range termsOf[resultID] {
				assocTermIDs = append(assocTermIDs, term.TermID)
			}

			persistedEnvelopeKind := ""
			persistedEnvelopeTypeName := ""
			if state.persistedEnvelope != nil {
				persistedEnvelopeKind = state.persistedEnvelope.Kind
				persistedEnvelopeTypeName = state.persistedEnvelope.TypeName
			}
			completeParts, completePartsPartial, offeredParts, cloudHolding := debugPartsLocked(res)

			if err := writeElem(CacheDebugResult{
				ValueState: func() any {
					if value, ok := UnwrapAs[interface{ CacheDebugValue() any }](state.self); ok {
						return value.CacheDebugValue()
					}
					return nil
				}(),
				EGraphDebugResult: EGraphDebugResult{
					SharedResultID:             uint64(res.id),
					OutputEqClassIDs:           outputEqIDs,
					RecordType:                 handleString(res.recordType),
					Description:                handleString(res.description),
					TypeName:                   typeName,
					IncomingOwnershipCount:     res.incomingOwnershipCount.Load(),
					HasValue:                   state.hasValue,
					PayloadState:               payloadState,
					HasPersistedEdge:           c.persistedEdgesByResult[res.id].resultID != 0,
					PersistedEdgeUnpruneable:   c.persistedEdgesByResult[res.id].unpruneable,
					PersistedEdgeExpiresAtUnix: c.persistedEdgesByResult[res.id].expiresAtUnix,
					Replacements:               res.replacements,
					Indexed:                    len(c.currentKeysLocked(res.id)) > 0,
					ExplicitDeps:               depIDs,
					HeldDependencyResults:      len(res.deps),
					SnapshotLinks:              links,
					FromImage:                  fromImageLocked(res),
				},
				ResultCall:                            writtenFrame,
				ResultCallTooLarge:                    frameTooLarge,
				ResultCallRecipeDigest:                observed.recipeDigest,
				ResultCallRecipeDigestError:           observed.recipeDigestErr,
				ResultCallContentPreferredDigest:      observed.contentPreferredDigest,
				ResultCallContentPreferredDigestError: observed.contentPreferredDigestErr,
				ResultCallInputDigests:                observed.inputDigests,
				ResultCallInputDigestsError:           observed.inputDigestsErr,
				AssociatedTermIDs:                     assocTermIDs,
				IndexedDigests:                        indexedDigestsByResult[resultID],
				ExpiresAtUnix:                         res.expiresAtUnix,
				CreatedAtUnixNano:                     state.createdAtUnixNano,
				LastUsedAtUnixNano:                    state.lastUsedAtUnixNano,
				CacheUsageSizeByIdentity: func() map[string]int64 {
					if len(res.cacheUsageSizeByIdentity) == 0 {
						return nil
					}
					cp := make(map[string]int64, len(res.cacheUsageSizeByIdentity))
					for identity, sizeBytes := range res.cacheUsageSizeByIdentity {
						cp[identity] = sizeBytes
					}
					return cp
				}(),
				PersistedEnvelopeKind:     persistedEnvelopeKind,
				PersistedEnvelopeTypeName: persistedEnvelopeTypeName,
				CompleteParts:             completeParts,
				CompletePartsPartial:      completePartsPartial,
				OfferedParts:              offeredParts,
				CloudHolding:              cloudHolding,
				Run:                       res.run,
				RunOfImage:                res.runOfImage,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}

	if err := writeArrayField("result_digest_indexes", func(writeElem func(any) error) error {
		for _, dig := range slices.Sorted(maps.Keys(resultsByIndexedDigest)) {
			if err := writeElem(CacheDebugResultDigestIndex{
				Digest:          dig,
				SharedResultIDs: resultsByIndexedDigest[dig],
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}

	if err := writeArrayField("terms", func(writeElem func(any) error) error {
		for term := range c.debugTermsLocked() {
			if err := writeElem(term); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}

	if err := writeArrayField("result_terms", func(writeElem func(any) error) error {
		for _, resultID := range resultIDs {
			for _, term := range termsOf[resultID] {
				if err := writeElem(term); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}

	digests, classes := c.debugClassesLocked()
	if err := writeArrayField("digests", func(writeElem func(any) error) error {
		for _, dig := range digests {
			if err := writeElem(dig); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := writeArrayField("eq_classes", func(writeElem func(any) error) error {
		for _, class := range classes {
			if err := writeElem(class); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}

	if len(c.ongoingCalls) > 0 {
		if err := writeArrayField("ongoing_calls", func(writeElem func(any) error) error {
			keys := make([]callConcurrencyKeys, 0, len(c.ongoingCalls))
			for key := range c.ongoingCalls {
				keys = append(keys, key)
			}
			slices.SortFunc(keys, func(a, b callConcurrencyKeys) int {
				switch {
				case a.callKey < b.callKey:
					return -1
				case a.callKey > b.callKey:
					return 1
				case a.recipe < b.recipe:
					return -1
				case a.recipe > b.recipe:
					return 1
				case a.concurrencyKey < b.concurrencyKey:
					return -1
				case a.concurrencyKey > b.concurrencyKey:
					return 1
				case a.session < b.session:
					return -1
				case a.session > b.session:
					return 1
				default:
					return 0
				}
			})
			for _, key := range keys {
				call := c.ongoingCalls[key]
				if call == nil {
					continue
				}
				// The callback records its error before closing waitCh, without
				// callsMu, so read it only after receiving from waitCh. Its
				// result is published without callsMu too, while the call is
				// still listed here; a published result is in "results".
				completed := false
				var callErr error
				select {
				case <-call.waitCh:
					completed = true
					callErr = call.err
				default:
				}
				entry := CacheDebugOngoingCall{
					CallKey:         key.callKey,
					ConcurrencyKey:  key.concurrencyKey,
					Session:         key.session,
					ProducerSession: call.producerSession,
					Shared:          c.sharedRunIndexedLocked(call),
					ForeignWaiters:  int(call.foreignActive.Load()),
					Waiters:         call.waiters,
					IsPersistable:   call.isPersistable.Load(),
					TTLSeconds:      call.ttlSeconds,
					Completed:       completed,
				}
				if callErr != nil {
					entry.Error = callErr.Error()
				}
				if err := writeElem(entry); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}

	if len(c.ongoingArbitraryCalls) > 0 {
		if err := writeArrayField("ongoing_arbitrary_calls", func(writeElem func(any) error) error {
			keys := make([]string, 0, len(c.ongoingArbitraryCalls))
			for key := range c.ongoingArbitraryCalls {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			for _, key := range keys {
				call := c.ongoingArbitraryCalls[key]
				if call == nil {
					continue
				}
				completed := false
				select {
				case <-call.waitCh:
					completed = true
				default:
				}
				entry := CacheDebugArbitraryCall{
					CallKey:           key,
					Waiters:           call.waiters,
					OwnerSessionCount: call.ownerSessionCount,
					Completed:         completed,
					HasValue:          call.value != nil,
				}
				if call.value != nil {
					entry.ValueType = fmt.Sprintf("%T", call.value)
				}
				if call.err != nil {
					entry.Error = call.err.Error()
				}
				if err := writeElem(entry); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}

	if len(c.completedArbitraryCalls) > 0 {
		if err := writeArrayField("completed_arbitrary_calls", func(writeElem func(any) error) error {
			keys := make([]string, 0, len(c.completedArbitraryCalls))
			for key := range c.completedArbitraryCalls {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			for _, key := range keys {
				call := c.completedArbitraryCalls[key]
				if call == nil {
					continue
				}
				entry := CacheDebugArbitraryCall{
					CallKey:           key,
					Waiters:           call.waiters,
					OwnerSessionCount: call.ownerSessionCount,
					Completed:         true,
					HasValue:          call.value != nil,
				}
				if call.value != nil {
					entry.ValueType = fmt.Sprintf("%T", call.value)
				}
				if call.err != nil {
					entry.Error = call.err.Error()
				}
				if err := writeElem(entry); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}

	if _, err := bw.WriteString("}"); err != nil {
		return err
	}
	return bw.Flush()
}
