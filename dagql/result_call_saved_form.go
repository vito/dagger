package dagql

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/dagger/dagger/dagql/call"
)

// A frame names by its call an input that has no result (ResultCallRef.Call),
// and the frames of that call are shared wherever its recipe shares them. JSON
// has no way to say that a call was already written, so the JSON of a frame
// writes such a call once for every path to it (inlineCallBytes).
//
// A recipe ID does have a way: it holds each call once, by its digest
// (callpbv1.RecipeDAG). So an engine's save writes a call an argument names
// inline as its encoded ID (ResultCallLiteral.CallID) when an ID can stand for
// it, and a start reads the call back from the ID, with its frames shared
// again. Nothing but the JSON of a saved frame changes: the frame in memory
// names the call as it did, and so do the JSON of an export and of a
// blob-backed cache's records.
//
// An ID stands for a call when every frame of it is one an ID carries whole
// (callsAsIDs), and decoding the ID gives back the same frames
// (encodedCallID). What it does not stand for is written nested, as before:
//
//   - a call that names a result, by its number: the ID of one would hold the
//     result's own recipe in place of the reference to it;
//   - a call known only by its recipe digest (ResultCallKindRecipe), or a
//     synthetic one;
//   - a call with a sensitive argument, which an ID leaves out;
//   - a call whose frames carry what a frame knows of its field
//     (ProfileSkip, FollowsFromInputs), which an ID has no place for;
//   - a call a frame names as its receiver or its module, and not in an
//     argument: only an argument is ever given as a recipe and carried
//     through (InputSpec.LazyRef), and a literal has room to name the ID
//     where a reference has none.

// inlineCallCount is what the calls a frame names inline take to write: the
// bytes of those written nested in the frame's JSON, and those of the IDs of
// the ones written as IDs.
type inlineCallCount struct {
	nested, ids int64
}

// inlineCallCounter estimates what the calls a frame names inline take to
// write, by visiting each frame once. A call written nested is counted once
// for every path to it, as its JSON writes it: what was counted for a frame
// is added wherever the frame is named again. An ID is counted for each of
// its call's frames once, and once for every path to the argument that names
// it. Neither count grows past its limit and one.
type inlineCallCounter struct {
	// asIDs says the frame is written as an engine's save writes it
	// (savedForm): a call an argument names inline is written as an ID
	// when one can stand for it.
	asIDs                bool
	nestedLimit, idLimit int64
	writable             callsAsIDs
	nested               map[*ResultCall]inlineCallCount
	ids                  map[*ResultCall]int64
}

// inputs counts the calls frame itself names inline, and not frame.
func (count *inlineCallCounter) inputs(frame *ResultCall) inlineCallCount {
	var n inlineCallCount
	frame.inlineCalls(func(named *ResultCall, arg *ResultCallLiteral) bool {
		var c inlineCallCount
		if arg != nil && count.asIDs && count.writtenAsID(named) {
			c.ids = count.idBytes(named)
		} else {
			c = count.nestedCall(named)
		}
		// Each sum is of two counts that are at most a limit and one.
		n.nested = min(n.nested+c.nested, count.nestedLimit+1)
		n.ids = min(n.ids+c.ids, count.idLimit+1)
		return n.nested <= count.nestedLimit && n.ids <= count.idLimit
	})
	return n
}

func (count *inlineCallCounter) writtenAsID(frame *ResultCall) bool {
	if count.writable == nil {
		count.writable = callsAsIDs{}
	}
	return count.writable.is(frame)
}

// nestedCall counts frame written nested: its own JSON, and the calls it
// names inline.
func (count *inlineCallCounter) nestedCall(frame *ResultCall) inlineCallCount {
	if n, done := count.nested[frame]; done {
		return n
	}
	if count.nested == nil {
		count.nested = map[*ResultCall]inlineCallCount{}
	}
	// A frame doesn't name itself. Were one to, it counts once.
	count.nested[frame] = inlineCallCount{}
	n := count.inputs(frame)
	n.nested = min(n.nested+frame.ownWrittenBytes(), count.nestedLimit+1)
	count.nested[frame] = n
	return n
}

// idBytes estimates the length of the encoded ID of the call root: each of
// its frames once, as protobuf of about the length of the frame's own JSON,
// in base64.
func (count *inlineCallCounter) idBytes(root *ResultCall) int64 {
	if n, done := count.ids[root]; done {
		return n
	}
	var n int64
	seen := map[*ResultCall]struct{}{}
	var add func(frame *ResultCall) bool
	add = func(frame *ResultCall) bool {
		if _, done := seen[frame]; done {
			return true
		}
		seen[frame] = struct{}{}
		n += frame.ownWrittenBytes() * 4 / 3
		if n > count.idLimit {
			n = count.idLimit + 1
			return false
		}
		return frame.inlineCalls(func(named *ResultCall, _ *ResultCallLiteral) bool {
			return add(named)
		})
	}
	add(root)
	if count.ids == nil {
		count.ids = map[*ResultCall]int64{}
	}
	count.ids[root] = n
	return n
}

// savedInlineCallBytes estimates what the calls frame names inline take in
// the JSON an engine's save writes for it (savedForm): the bytes of those it
// writes nested, counted as inlineCallBytes counts them, and the bytes of the
// IDs it writes in place of the others. Each is one more than its limit once
// it is past it.
//
// It only reads the frame, and nothing of the cache.
func (frame *ResultCall) savedInlineCallBytes(nestedLimit, idLimit int64) (nested, ids int64) {
	if frame == nil {
		return 0, 0
	}
	count := inlineCallCounter{asIDs: true, nestedLimit: nestedLimit, idLimit: idLimit}
	n := count.inputs(frame)
	return n.nested, n.ids
}

// callsAsIDs says of a call whether a recipe ID carries every frame of it
// whole, and remembers what it said of each frame. Whether the ID gives the
// call back is for the save to find as it encodes it (encodedCallID).
type callsAsIDs map[*ResultCall]bool

func (ids callsAsIDs) is(frame *ResultCall) bool {
	if ok, done := ids[frame]; done {
		return ok
	}
	// A frame doesn't name itself. One that did has no ID.
	ids[frame] = false
	ok := ids.frame(frame)
	ids[frame] = ok
	return ok
}

func (ids callsAsIDs) frame(frame *ResultCall) bool {
	if frame.Kind != ResultCallKindField || frame.Field == "" || frame.SyntheticOp != "" || frame.Recipe != "" ||
		frame.Type == nil || frame.ProfileSkip || frame.FollowsFromInputs {
		return false
	}
	for _, extra := range frame.ExtraDigests {
		if extra.Digest == "" {
			return false
		}
	}
	if frame.Receiver != nil && !ids.ref(frame.Receiver) {
		return false
	}
	if frame.Module != nil && !ids.ref(frame.Module.ResultRef) {
		return false
	}
	return ids.args(frame.Args) && ids.args(frame.ImplicitInputs)
}

func (ids callsAsIDs) ref(ref *ResultCallRef) bool {
	return ref != nil && ref.ResultID == 0 && ref.Call != nil && ids.is(ref.Call)
}

func (ids callsAsIDs) args(args []*ResultCallArg) bool {
	for _, arg := range args {
		if arg == nil || arg.IsSensitive || !ids.literal(arg.Value) {
			return false
		}
	}
	return true
}

func (ids callsAsIDs) literal(lit *ResultCallLiteral) bool {
	if lit == nil || lit.CallID != nil {
		return false
	}
	switch lit.Kind {
	case ResultCallLiteralKindNull, ResultCallLiteralKindBool, ResultCallLiteralKindInt, ResultCallLiteralKindFloat,
		ResultCallLiteralKindString, ResultCallLiteralKindBytes, ResultCallLiteralKindEnum, ResultCallLiteralKindDigestedString:
		return true
	case ResultCallLiteralKindResultRef:
		return ids.ref(lit.ResultRef)
	case ResultCallLiteralKindList:
		for _, item := range lit.ListItems {
			if !ids.literal(item) {
				return false
			}
		}
		return true
	case ResultCallLiteralKindObject:
		return ids.args(lit.ObjectFields)
	default:
		return false
	}
}

// savedForm returns frame as an engine's save writes it: with each call an
// argument names inline, in frame or in a call frame names inline and the
// save writes nested, named by its encoded ID (ResultCallLiteral.CallID) when
// an ID can stand for it. It is frame itself when there is no such call, and
// a copy of it otherwise: frame is not changed.
//
// The save counted the calls it expected to write as IDs when it read the
// entry (savedInlineCallBytes). One whose ID does not give it back is
// written nested after all, and the save fails for a frame that then writes
// more of them than it may (maxSavedInlineCallBytes).
//
// It only reads the frame, and nothing of the cache: no call an ID stands
// for names a result.
func (frame *ResultCall) savedForm(ctx context.Context) (*ResultCall, error) {
	if frame == nil || frame.inlineCalls(func(*ResultCall, *ResultCallLiteral) bool { return false }) {
		return frame, nil
	}
	written := frame.clone()
	form := savedFormCalls{writable: callsAsIDs{}, visited: map[*ResultCall]struct{}{}}
	form.collect(written)
	if len(form.args) == 0 {
		return frame, nil
	}
	// Every ID is encoded before any literal is changed: a call written
	// nested where one names it can be part of a call written as an ID
	// where another does.
	encoded := make(map[*ResultCall]*string, len(form.args))
	nested := false
	for _, arg := range form.args {
		named := arg.ResultRef.Call
		if _, done := encoded[named]; done {
			continue
		}
		var id *string
		if enc, ok := encodedCallID(ctx, named); ok {
			id = &enc
		}
		encoded[named] = id
		nested = nested || id == nil
	}
	for _, arg := range form.args {
		if id := encoded[arg.ResultRef.Call]; id != nil {
			arg.CallID, arg.ResultRef = id, nil
		}
	}
	if nested && written.inlineCallBytes(maxSavedInlineCallBytes) > maxSavedInlineCallBytes {
		return nil, fmt.Errorf("call frame names a call inline that no ID gives back, and that takes more than %d bytes to write nested", maxSavedInlineCallBytes)
	}
	return written, nil
}

// savedFormCalls collects the literals of a frame that name a call an ID
// can stand for (callsAsIDs), in the frame and in the calls it names inline
// that are written nested.
type savedFormCalls struct {
	writable callsAsIDs
	visited  map[*ResultCall]struct{}
	args     []*ResultCallLiteral
}

func (form *savedFormCalls) collect(frame *ResultCall) {
	if _, done := form.visited[frame]; done {
		return
	}
	form.visited[frame] = struct{}{}
	frame.inlineCalls(func(named *ResultCall, arg *ResultCallLiteral) bool {
		if arg != nil && form.writable.is(named) {
			form.args = append(form.args, arg)
		} else {
			form.collect(named)
		}
		return true
	})
}

// encodedCallID returns the encoded recipe ID of the call named, and whether
// the ID stands for it: decoding it gives back frames that are the same as
// the call's, field for field, and that compute the content-preferred
// digests the call's frames carry.
func encodedCallID(ctx context.Context, named *ResultCall) (string, bool) {
	id, err := named.recipeID(ctx, nil)
	if err != nil {
		return "", false
	}
	encoded, err := id.Encode()
	if err != nil {
		return "", false
	}
	back, err := callFromEncodedID(encoded)
	if err != nil {
		return "", false
	}
	same := sameCalls{}
	if !same.frame(named, back) || !same.contentPreferred() {
		return "", false
	}
	return encoded, true
}

// callFromEncodedID returns the call an encoded recipe ID holds, as a load
// of that recipe carries an argument through (resultCallFromRecipeIDInput):
// its frames are shared wherever the recipe shares them.
func callFromEncodedID(encoded string) (*ResultCall, error) {
	var id call.ID
	if err := id.Decode(encoded); err != nil {
		return nil, err
	}
	if id.IsHandle() || id.Call() == nil {
		return nil, fmt.Errorf("encoded call ID holds no recipe")
	}
	// A recipe ID names no result: nothing of a context is read.
	frame, err := resultCallFromRecipeIDInput(context.Background(), &id, recipeCallMemo{})
	if err != nil {
		return nil, err
	}
	if frame == nil {
		return nil, fmt.Errorf("encoded call ID holds no call")
	}
	return frame, nil
}

// loadCallIDs gives frame, as decoded from the JSON of a saved frame, the
// calls that JSON names by their IDs (ResultCallLiteral.CallID): each
// literal names its call by reference again, as the frame the save wrote
// did. Each ID is decoded by itself, as an argument given as a recipe is.
func (frame *ResultCall) loadCallIDs() error {
	if frame == nil {
		return nil
	}
	var err error
	var load func(frame *ResultCall) bool
	literal := func(lit *ResultCallLiteral) bool {
		if lit.CallID == nil {
			return true
		}
		if lit.Kind != ResultCallLiteralKindResultRef || lit.ResultRef != nil {
			err = fmt.Errorf("%s literal names a call by its ID beside its value", lit.Kind)
			return false
		}
		var named *ResultCall
		if named, err = callFromEncodedID(*lit.CallID); err != nil {
			err = fmt.Errorf("call ID: %w", err)
			return false
		}
		lit.ResultRef, lit.CallID = &ResultCallRef{Call: named}, nil
		return true
	}
	load = func(frame *ResultCall) bool {
		// The calls the JSON wrote nested are a tree, each frame its own.
		// They are visited before any ID of the frame is decoded: a
		// decoded call holds no ID, and its frames are shared.
		if !frame.inlineCalls(func(named *ResultCall, _ *ResultCallLiteral) bool { return load(named) }) {
			return false
		}
		for _, args := range [2][]*ResultCallArg{frame.Args, frame.ImplicitInputs} {
			for _, arg := range args {
				if arg != nil && !arg.Value.literals(literal) {
					return false
				}
			}
		}
		return true
	}
	load(frame)
	return err
}

// literals calls visit with lit and each literal in it. It stops, and returns
// false, once visit does.
func (lit *ResultCallLiteral) literals(visit func(*ResultCallLiteral) bool) bool {
	if lit == nil {
		return true
	}
	if !visit(lit) {
		return false
	}
	for _, item := range lit.ListItems {
		if !item.literals(visit) {
			return false
		}
	}
	for _, field := range lit.ObjectFields {
		if field != nil && !field.Value.literals(visit) {
			return false
		}
	}
	return true
}

// sameCalls compares a call with the one its ID decoded to, and remembers
// which frame of the second stands for each frame of the first.
type sameCalls map[*ResultCall]*ResultCall

// frame says whether b is a as an ID carries it: the same in everything a
// frame's JSON writes but the content-preferred digest it carries
// (contentPreferred).
func (same sameCalls) frame(a, b *ResultCall) bool {
	if a == nil || b == nil {
		return a == b
	}
	if stood, done := same[a]; done {
		return stood == b
	}
	same[a] = b
	if a.Kind != b.Kind || a.Field != b.Field || a.SyntheticOp != b.SyntheticOp || a.View != b.View || a.Nth != b.Nth ||
		a.ProfileSkip != b.ProfileSkip || a.FollowsFromInputs != b.FollowsFromInputs || a.Recipe != b.Recipe ||
		!slices.Equal(a.EffectIDs, b.EffectIDs) || !slices.Equal(a.ExtraDigests, b.ExtraDigests) {
		return false
	}
	for at, bt := a.Type, b.Type; at != nil || bt != nil; at, bt = at.Elem, bt.Elem {
		if at == nil || bt == nil || at.NamedType != bt.NamedType || at.NonNull != bt.NonNull {
			return false
		}
	}
	if (a.Module == nil) != (b.Module == nil) {
		return false
	}
	if a.Module != nil && (a.Module.Name != b.Module.Name || a.Module.Ref != b.Module.Ref || a.Module.Pin != b.Module.Pin ||
		!same.ref(a.Module.ResultRef, b.Module.ResultRef)) {
		return false
	}
	return same.ref(a.Receiver, b.Receiver) && same.args(a.Args, b.Args) && same.args(a.ImplicitInputs, b.ImplicitInputs)
}

func (same sameCalls) ref(a, b *ResultCallRef) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ResultID == 0 && b.ResultID == 0 && same.frame(a.Call, b.Call)
}

func (same sameCalls) args(a, b []*ResultCallArg) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] == nil || b[i] == nil || a[i].Name != b[i].Name || a[i].IsSensitive != b[i].IsSensitive ||
			!same.literal(a[i].Value, b[i].Value) {
			return false
		}
	}
	return true
}

func (same sameCalls) literal(a, b *ResultCallLiteral) bool {
	if a == nil || b == nil || a.Kind != b.Kind || a.CallID != nil || b.CallID != nil ||
		a.BoolValue != b.BoolValue || a.IntValue != b.IntValue || a.FloatValue != b.FloatValue ||
		a.StringValue != b.StringValue || !bytes.Equal(a.BytesValue, b.BytesValue) || a.EnumValue != b.EnumValue ||
		a.DigestedStringValue != b.DigestedStringValue || a.DigestedStringDigest != b.DigestedStringDigest ||
		len(a.ListItems) != len(b.ListItems) {
		return false
	}
	for i := range a.ListItems {
		if !same.literal(a.ListItems[i], b.ListItems[i]) {
			return false
		}
	}
	return same.ref(a.ResultRef, b.ResultRef) && same.args(a.ObjectFields, b.ObjectFields)
}

// contentPreferred says whether each frame an ID decoded to computes the
// content-preferred digest that the frame it stands for carries for its
// recipe (ResultCall.ContentPreferred): an ID has no place for the value, so
// a frame read back from one computes it. Its inputs are all calls named
// inline, which carry their content digests with them, so it computes the
// same wherever it is read.
func (same sameCalls) contentPreferred() bool {
	for a, b := range same {
		carried := a.carriedContentPreferred()
		if carried == nil {
			continue
		}
		recipe, err := b.deriveRecipeDigest(nil)
		if err != nil {
			return false
		}
		if carried.Recipe != recipe {
			// It is of another recipe: the frame does not use it.
			continue
		}
		computed, err := b.deriveContentPreferredDigest(nil)
		if err != nil || computed != carried.Digest {
			return false
		}
	}
	return true
}
