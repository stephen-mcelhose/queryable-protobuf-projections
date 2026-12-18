package projection

import (
	"errors"
	"fmt"
	"sort"
)

// CompilePlan validates a sidecar Manifest against a pure SchemaTree (fail-closed)
// and emits a CompiledPlan ready for Encode.
func CompilePlan(tree SchemaTree, manifest Manifest, reg *BijectiveRegistry) (CompiledPlan, error) {
	if err := validateManifestHeader(manifest); err != nil {
		return CompiledPlan{}, err
	}
	compiler := newPlanCompiler(manifest, reg)
	compiler.walkTree(tree.Fields)
	return compiler.buildPlan(tree.RootShortName)
}

func validateManifestHeader(m Manifest) error {
	if m.Profile == "" || m.RootMessage == "" || m.Fields == nil {
		return fmt.Errorf("%w: manifest must define profile, root_message, and fields", ErrFailClosedViolation)
	}
	return nil
}

type planCompiler struct {
	manifest Manifest
	reg      *BijectiveRegistry
	untagged []string
	errs     []error
	used     map[string]struct{}
	columns  []ColumnSpec
	derived  []string
	ignored  []string
	visited  int
}

func newPlanCompiler(manifest Manifest, reg *BijectiveRegistry) *planCompiler {
	if reg == nil {
		reg = NewRegistry()
	}
	return &planCompiler{
		manifest: manifest,
		reg:      reg,
		used:     make(map[string]struct{}, len(manifest.Fields)),
	}
}

func (pc *planCompiler) walkTree(fields []SchemaField) {
	pc.walk(fields, walkContext{})
}

type walkContext struct {
	protoPrefix     string
	jsonPrefix      []string
	repeatedRoot    string
	repeatedJSONKey string
	subtableBranch  string
	subtableJSONKey string
}

func (pc *planCompiler) walk(fields []SchemaField, ctx walkContext) {
	for _, f := range fields {
		pc.visited++
		nextCtx := advanceWalkContext(ctx, f)
		if tag, tagged := pc.manifest.Fields[nextCtx.protoPrefix]; tagged {
			pc.recordTaggedField(nextCtx, f, tag)
			continue
		}
		if f.IsMessage && !f.IsWellKnown && !f.IsMap && !f.IsRecursive {
			pc.walk(f.Children, nextCtx)
			continue
		}
		pc.untagged = append(pc.untagged, nextCtx.protoPrefix)
	}
}

func advanceWalkContext(ctx walkContext, f SchemaField) walkContext {
	fpath := f.Name
	if ctx.protoPrefix != "" {
		fpath = ctx.protoPrefix + "." + f.Name
	}
	jname := f.JSONName
	if jname == "" {
		jname = f.Name
	}
	nextCtx := ctx
	nextCtx.protoPrefix = fpath
	nextCtx.jsonPrefix = append(append([]string(nil), ctx.jsonPrefix...), jname)
	if f.IsRepeated && !f.IsMap && nextCtx.repeatedRoot == "" {
		nextCtx.repeatedRoot = fpath
		nextCtx.repeatedJSONKey = jname
	}
	if ctx.repeatedRoot != "" && nextCtx.subtableBranch == "" && f.IsMessage && !f.IsWellKnown && !f.IsMap {
		nextCtx.subtableBranch = f.Name
		nextCtx.subtableJSONKey = jname
	}
	return nextCtx
}

func (pc *planCompiler) recordTaggedField(ctx walkContext, f SchemaField, tag FieldTag) {
	pc.used[ctx.protoPrefix] = struct{}{}
	if err := validateFieldTag(ctx.protoPrefix, f, tag, pc.reg); err != nil {
		pc.errs = append(pc.errs, err)
		return
	}
	switch strat := tag.Strategy.Canonical(); strat {
	case StrategyIgnored:
		pc.ignored = append(pc.ignored, ctx.protoPrefix)
	case StrategyDerived:
		pc.derived = append(pc.derived, ctx.protoPrefix)
	default:
		pc.columns = append(pc.columns, ColumnSpec{
			ProtoPath:       ctx.protoPrefix,
			JSONPath:        ctx.jsonPrefix,
			Strategy:        strat,
			Options:         fieldTagOptions(tag),
			RepeatedRoot:    ctx.repeatedRoot,
			RepeatedJSONKey: ctx.repeatedJSONKey,
			SubtableBranch:  ctx.subtableBranch,
			SubtableJSONKey: ctx.subtableJSONKey,
			IsMap:           f.IsMap,
		})
	}
}

func (pc *planCompiler) buildPlan(rootShortName string) (CompiledPlan, error) {
	if err := pc.finalizeErrors(); err != nil {
		return CompiledPlan{}, err
	}
	return CompiledPlan{
		Profile:            pc.manifest.Profile,
		RootShortName:      rootShortName,
		Columns:            pc.columns,
		DerivedPaths:       pc.derived,
		IgnoredPaths:       pc.ignored,
		VisitedProtoFields: pc.visited,
	}, nil
}

func (pc *planCompiler) finalizeErrors() error {
	var stale []string
	for k := range pc.manifest.Fields {
		if _, ok := pc.used[k]; !ok {
			stale = append(stale, k)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		pc.errs = append(pc.errs, fmt.Errorf("%w: manifest contains unknown/unreachable proto paths: %v", ErrFailClosedViolation, stale))
	}
	if len(pc.untagged) > 0 {
		pc.errs = append(pc.errs, fmt.Errorf("%w: fail-closed violation: %d proto field(s) lack an explicit ADR-0003 EncodingStrategy: %v", ErrFailClosedViolation, len(pc.untagged), pc.untagged))
	}
	if len(pc.errs) > 0 {
		return errors.Join(pc.errs...)
	}
	return nil
}

func validateFieldTag(fpath string, f SchemaField, tag FieldTag, reg *BijectiveRegistry) error {
	if tag.Strategy == StrategyUnspecified || tag.Strategy == "" {
		return fmt.Errorf("%w: field %q uses ENCODING_UNSPECIFIED (forbidden by ADR-0003 fail-closed policy)", ErrFailClosedViolation, fpath)
	}
	if !tag.Strategy.IsValid() {
		return fmt.Errorf("%w: field %q has invalid strategy %q", ErrFailClosedViolation, fpath, tag.Strategy)
	}
	if tag.Strategy == StrategyIgnored || tag.Strategy == StrategyDerived {
		return nil
	}
	if tag.Strategy == StrategyBijective {
		if _, ok := reg.Lookup(tag.Codec); !ok {
			return fmt.Errorf("%w: field %q requires registered BIJECTIVE codec, got %q", ErrCodecNotFound, fpath, tag.Codec)
		}
	}
	if f.IsMessage && !f.IsWellKnown && !f.IsMap {
		if tag.Strategy == StrategyEnum && tag.Mode == "presence_bit" {
			return nil
		}
		return fmt.Errorf("%w: message field %q cannot use leaf strategy %s (tag subfields, IGNORED, or ENUM mode=presence_bit)", ErrFailClosedViolation, fpath, tag.Strategy)
	}
	if f.IsMap && tag.Strategy != StrategyShreddedMap {
		return fmt.Errorf("%w: map field %q must use SHREDDED_MAP or IGNORED, got %s", ErrFailClosedViolation, fpath, tag.Strategy)
	}
	return nil
}

func fieldTagOptions(tag FieldTag) map[string]any {
	opts := map[string]any{}
	if tag.Codec != "" {
		opts["codec"] = tag.Codec
	}
	if tag.Precision != "" {
		opts["precision"] = tag.Precision
	}
	if tag.Mode != "" {
		opts["mode"] = tag.Mode
	}
	if tag.ValidateDerivedJSON != "" {
		opts["validate_derived_json"] = tag.ValidateDerivedJSON
	}
	if tag.FallbackJSON != "" {
		opts["fallback_json"] = tag.FallbackJSON
	}
	if tag.Required {
		opts["required"] = true
	}
	return opts
}
