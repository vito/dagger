package core

import (
	"context"
	"fmt"

	"github.com/dagger/dagger/internal/buildkit/util/bklog"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/slog"
)

type InterfaceType struct {
	mod dagql.ObjectResult[*Module]

	// the type def metadata, with namespacing already applied
	typeDef *InterfaceTypeDef
}

var _ ModType = (*InterfaceType)(nil)

type loadedIfaceImpl struct {
	val     dagql.AnyObjectResult
	valType ModType
}

func (iface *InterfaceType) ConvertFromSDKResult(ctx context.Context, value any) (dagql.AnyResult, error) {
	if value == nil {
		// TODO remove if this is OK. Why is this not handled by a wrapping Nullable instead?
		slog.Warn("InterfaceType.ConvertFromSDKResult: got nil value")
		return nil, nil
	}

	if encoded, ok := value.(string); ok {
		var id call.ID
		if err := id.Decode(encoded); err != nil {
			return nil, fmt.Errorf("decode ID: %w", err)
		}
		value = dagql.NewAnyID(&id)
	}
	ref, ok := value.(dagql.IDable)
	if !ok {
		return nil, fmt.Errorf("unexpected interface value type for conversion from sdk result %T: %+v", value, value)
	}
	impl, err := iface.loadImpl(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("load interface implementation: %w", err)
	}

	// An SDK can supply arbitrary object IDs. Retaining the exact object
	// doesn't exempt it from the same subtype check as an SDK handle.
	checkType, err := impl.valType.TypeDef(ctx)
	if err != nil {
		return nil, fmt.Errorf("load interface implementation typedef: %w", err)
	}
	ifaceType, err := iface.TypeDef(ctx)
	if err != nil {
		return nil, fmt.Errorf("interface typedef: %w", err)
	}
	if !checkType.Self().IsSubtypeOf(ifaceType.Self(), CallerView(ctx)) {
		return nil, fmt.Errorf("type %s does not implement interface %s", impl.val.Type().Name(), iface.typeDef.Name)
	}
	return impl.val, nil
}

func (iface *InterfaceType) loadImpl(ctx context.Context, ref dagql.IDable) (*loadedIfaceImpl, error) {
	id, err := ref.ID()
	if err != nil {
		if obj, ok := ref.(dagql.AnyObjectResult); ok {
			// Detached objects have no handle; use the available dependency types.
			return resolveIfaceImpl(ctx, iface.mod.Self().Deps, obj)
		}
		return nil, fmt.Errorf("get interface ID: %w", err)
	}
	query, err := CurrentQuery(ctx)
	if err != nil {
		return nil, fmt.Errorf("current query: %w", err)
	}
	if id == nil || !id.IsHandle() || id.EngineResultID() == 0 {
		return nil, fmt.Errorf("load interface implementation: expected attached result ID")
	}
	// Resolve the schema and the value from the same publication. A retained
	// result already has its frame; an SDK ID alone is an ordinary load.
	var frame *dagql.ResultCall
	result, retained := ref.(dagql.AnyResult)
	if retained {
		frame, err = result.ResultCall()
	} else {
		frame, err = sdkInterfaceCall(ctx, id)
	}
	if err != nil {
		return nil, fmt.Errorf("load interface implementation call: %w", err)
	}
	deps, err := query.ModDepsForCall(ctx, frame)
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	dag, err := deps.Schema(ctx)
	if err != nil {
		return nil, fmt.Errorf("load dependency schema: %w", err)
	}
	load := dag.Load
	if retained {
		load = dag.LoadStoredObject
	}
	objVal, err := load(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("load interface implementation: %w", err)
	}
	return resolveIfaceImpl(ctx, deps, objVal)
}

func sdkInterfaceCall(ctx context.Context, id *call.ID) (*dagql.ResultCall, error) {
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("current client metadata: %w", err)
	}
	if md.SessionID == "" {
		return nil, fmt.Errorf("load interface implementation: empty session ID")
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine cache: %w", err)
	}
	return cache.ResultCallByResultID(ctx, md.SessionID, id.EngineResultID())
}

func resolveIfaceImpl(ctx context.Context, deps *SchemaBuilder, objVal dagql.AnyObjectResult) (*loadedIfaceImpl, error) {
	typeName := objVal.ObjectType().TypeName()

	var modType ModType
	var found bool
	objTypeDef, err := SelectReferenceTypeDef(ctx, "withObject", "name", typeName)
	if err != nil {
		return nil, fmt.Errorf("build object type def for %q: %w", typeName, err)
	}

	// try first as an object, then as an interface
	modType, found, err = deps.ModTypeFor(ctx, objTypeDef.Self())
	if err != nil || !found {
		ifaceTypeDef, ifaceErr := SelectReferenceTypeDef(ctx, "withInterface", "name", typeName)
		if ifaceErr != nil {
			return nil, fmt.Errorf("build interface type def for %q: %w", typeName, ifaceErr)
		}
		modType, found, err = deps.ModTypeFor(ctx, ifaceTypeDef.Self())
	}
	if err != nil || !found {
		return nil, fmt.Errorf("could not find object or interface type for %q", typeName)
	}

	loadedImpl := &loadedIfaceImpl{
		val:     objVal,
		valType: modType,
	}
	return loadedImpl, nil
}

func (iface *InterfaceType) CollectContent(ctx context.Context, value dagql.AnyResult, content *CollectedContent) error {
	if value == nil {
		return content.CollectJSONable(nil)
	}

	loadedImpl, err := iface.loadImpl(ctx, value)
	if err != nil {
		return fmt.Errorf("load interface implementation: %w", err)
	}

	return loadedImpl.valType.CollectContent(ctx, loadedImpl.val, content)
}

func (iface *InterfaceType) ConvertToSDKInput(ctx context.Context, value dagql.Typed) (any, error) {
	if value == nil {
		return nil, nil
	}
	idable, ok := value.(dagql.IDable)
	if !ok {
		return nil, fmt.Errorf("unexpected interface value type for conversion to sdk input %T", value)
	}
	id, err := idable.ID()
	if err != nil {
		return nil, fmt.Errorf("get interface ID: %w", err)
	}
	if id == nil {
		return nil, nil
	}
	return id.Encode()
}

func (iface *InterfaceType) SourceMod() Mod {
	if iface.mod.Self() == nil {
		return nil
	}
	return NewUserMod(iface.mod)
}

func (iface *InterfaceType) Kind() TypeDefKind {
	return TypeDefKindInterface
}

func (iface *InterfaceType) TypeDef(ctx context.Context) (dagql.ObjectResult[*TypeDef], error) {
	var sourceMap dagql.Optional[dagql.ID[*SourceMap]]
	var err error
	if iface.typeDef.SourceMap.Valid {
		sourceMap, err = OptionalResultIDInput(iface.typeDef.SourceMap.Value)
		if err != nil {
			return dagql.ObjectResult[*TypeDef]{}, err
		}
	}
	return SelectReferenceTypeDef(ctx, "withInterface", "name", iface.typeDef.Name,
		dagql.NamedInput{Name: "description", Value: dagql.String(iface.typeDef.Description)},
		dagql.NamedInput{Name: "sourceMap", Value: sourceMap},
		dagql.NamedInput{Name: "sourceModuleName", Value: OptSourceModuleName(iface.typeDef.SourceModuleName)},
	)
}

func (iface *InterfaceType) Install(ctx context.Context, dag *dagql.Server) error {
	ctx = bklog.WithLogger(ctx, bklog.G(ctx).WithField("interface", iface.typeDef.Name))
	slog.ExtraDebug("installing interface")

	if iface.mod.Self() == nil {
		return fmt.Errorf("installing interface %q too early", iface.typeDef.Name)
	}

	ifaceTypeDef := iface.typeDef
	// Name is already a final GraphQL type name (normalized at creation,
	// module-namespaced at assembly). Don't normalize it again: the legacy
	// strcase rules aren't idempotent and would corrupt already-cased
	// multi-word names (e.g. "ModuleAOverlay" -> "ModuleAoverlay"). This
	// mirrors how objects are installed (see ModuleObject.TypeDefinition, which
	// uses TypeDef.Name as-is).
	ifaceName := ifaceTypeDef.Name
	// Interface field specs only describe their module: calls dispatch through
	// the concrete object's class, whose fields carry the module provider.
	moduleID, _, err := NewUserMod(iface.mod).FieldModule()
	if err != nil {
		return fmt.Errorf("failed to resolve module identity for interface %q: %w", ifaceName, err)
	}
	ifaceMod := iface.SourceMod()

	// Create a dagql.Interface instead of a Class — this is the first-class
	// interface representation that produces ast.Interface definitions.
	dagqlIface := dagql.NewInterface(ifaceName, formatGqlDescription(ifaceTypeDef.Description))

	// Add an "id" field so SDKs can generate proper ID handling methods
	// (e.g. XXX_GraphQLType, MarshalJSON) for interface types.
	dagqlIface.AddField(dagql.InterfaceFieldSpec{
		FieldSpec: dagql.FieldSpec{
			Name:        "id",
			Description: fmt.Sprintf("A unique identifier for this %s.", ifaceName),
			Type:        dagql.AnyID{},
		},
	})

	installDirectives := []*ast.Directive{}
	if iface.typeDef.SourceMap.Valid {
		installDirectives = append(installDirectives, iface.typeDef.SourceMap.Value.Self().TypeDirective())
	}

	// Add field specs from the interface's function definitions.
	// We keep the validation that return/arg types aren't from external deps.
	for _, fnTypeDefRes := range iface.typeDef.Functions {
		fnTypeDef := fnTypeDefRes.Self()
		// The typedef's name is already normalized (Namer.NewFunction), as an
		// object's is, and installed as it is. Normalizing it again would
		// rename it under the legacy rules, which aren't idempotent (e2eTest
		// is e2ETest once, e2Etest twice), so the interface's members wouldn't
		// match the objects implementing it.
		fnName := fnTypeDef.Name

		// check whether this is a pre-existing object from a dependency module
		returnModType, ok, err := iface.mod.Self().Deps.ModTypeFor(ctx, fnTypeDef.ReturnType.Self())
		if err != nil {
			return fmt.Errorf("failed to get mod type for type def: %w", err)
		}
		if ok {
			sameSourceMod := false
			if sourceMod := returnModType.SourceMod(); sourceMod != nil && ifaceMod != nil {
				sameSourceMod, err = sourceMod.Same(ifaceMod)
				if err != nil {
					return fmt.Errorf("compare return type source module for interface %q function %q: %w", ifaceName, fnName, err)
				}
			}
			// can either be a core type or a type from *this* module
			switch {
			case returnModType.SourceMod() == nil:
			case returnModType.SourceMod().Name() == ModuleName:
			case sameSourceMod:
			default:
				return fmt.Errorf("interface %q function %q cannot return external type from dependency module %q",
					ifaceName,
					fnName,
					returnModType.SourceMod().Name(),
				)
			}
		}

		fieldSpec := dagql.InterfaceFieldSpec{
			FieldSpec: dagql.FieldSpec{
				Name:             fnName,
				Description:      formatGqlDescription(fnTypeDef.Description),
				Type:             fnTypeDef.ReturnType.Self().ToTyped(),
				Module:           moduleID,
				DeprecatedReason: fnTypeDef.Deprecated,
			},
		}
		if fnTypeDef.SourceMap.Valid {
			fieldSpec.Directives = append(fieldSpec.Directives, fnTypeDef.SourceMap.Value.Self().TypeDirective())
		}

		for _, argMetadataRes := range fnTypeDef.Args {
			argMetadata := argMetadataRes.Self()
			// check whether this is a pre-existing object from a dependency module
			argModType, ok, err := iface.mod.Self().Deps.ModTypeFor(ctx, argMetadata.TypeDef.Self())
			if err != nil {
				return fmt.Errorf("failed to get mod type for type def: %w", err)
			}
			if ok {
				sameSourceMod := false
				if sourceMod := argModType.SourceMod(); sourceMod != nil && ifaceMod != nil {
					sameSourceMod, err = sourceMod.Same(ifaceMod)
					if err != nil {
						return fmt.Errorf("compare arg type source module for interface %q function %q arg %q: %w", ifaceName, fnName, argMetadata.Name, err)
					}
				}
				// can either be a core type or a type from *this* module
				switch {
				case argModType.SourceMod() == nil:
				case argModType.SourceMod().Name() == ModuleName:
				case sameSourceMod:
				default:
					return fmt.Errorf("interface %q function %q cannot accept arg %q of external type from dependency module %q",
						ifaceName,
						fnName,
						argMetadata.Name,
						argModType.SourceMod().Name(),
					)
				}
			}

			inputSpec := dagql.InputSpec{
				// Already normalized (Namer.NewFunctionArg), like fnName.
				Name:             argMetadata.Name,
				Description:      formatGqlDescription(argMetadata.Description),
				Type:             argMetadata.TypeDef.Self().ToInput(),
				DeprecatedReason: argMetadata.Deprecated,
				Directives:       argMetadata.TypeDef.Self().expectedTypeDirectives(),
			}
			if argMetadata.SourceMap.Valid {
				inputSpec.Directives = append(inputSpec.Directives, argMetadata.SourceMap.Value.Self().TypeDirective())
			}
			fieldSpec.Args.Add(inputSpec)
		}

		if fnTypeDef.AuthoredReturnType.Self() != nil {
			legacy := fieldSpec
			legacy.Type = fnTypeDef.AuthoredReturnType.Self().ToTyped()
			legacy.ViewFilter = BeforeVersion(fnTypeDef.ProjectionVersion())
			dagqlIface.AddField(legacy)
			fieldSpec.ViewFilter = AfterVersion(fnTypeDef.ProjectionVersion())
		}
		dagqlIface.AddField(fieldSpec)
	}

	// Install the interface into the dagql server schema.
	dag.InstallInterface(dagqlIface, installDirectives...)

	return nil
}

// interfaceTypedMarker is a Typed marker that returns an interface type name.
// Used by typedef.go to express interface return types in module function specs.
type interfaceTypedMarker struct {
	name string
}

var _ dagql.Typed = (*interfaceTypedMarker)(nil)

func (m *interfaceTypedMarker) Type() *ast.Type {
	return &ast.Type{
		NamedType: m.name,
		NonNull:   true,
	}
}
