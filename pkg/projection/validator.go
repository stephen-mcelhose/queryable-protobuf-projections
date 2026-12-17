package projection

import (
	"fmt"
	"sort"
	"strings"
)

type walkContext struct {
	protoPrefix     string
	jsonPrefix      []string
	repeatedRoot    string
	repeatedJSONKey string
	subtableBranch  string
	subtableJSONKey string
}

// CompilePlan validates a sidecar Manifest against a pure SchemaTree (fail-closed)
// and emits a CompiledPlan ready for Encode.
func CompilePlan(tree SchemaTree, manifest Manifest, reg *BijectiveRegistry) (CompiledPlan, error) {
	if manifest.Profile == "" || manifest.RootMessage == "" || manifest.Fields == nil {
		return CompiledPlan{}, fmt.Errorf("manifest must define profile, root_message, and fields")
	}
	if reg == nil {
		reg = NewRegistry()
	}

	var (
		untagged []string
		errs     []string
		used     = make(map[string]struct{}, len(manifest.Fields))
		columns  []ColumnSpec
		derived  []string
		ignored  []string
		visited  int
	)

	var walk func(fields []SchemaField, ctx walkContext)
	walk = func(fields []SchemaField, ctx walkContext) {
		for _, f := range fields {
			visited++
			fpath := f.Name
			if ctx.protoPrefix != "" {
				fpath = ctx.protoPrefix + "." + f.Name
			}
			jname := f.JSONName
			if jname == "" {
				jname = f.Name
			}
			jpath := append(append([]string(nil), ctx.jsonPrefix...), jname)

			nextCtx := ctx
			nextCtx.protoPrefix = fpath
			nextCtx.jsonPrefix = jpath
			if f.IsRepeated && !f.IsMap && nextCtx.repeatedRoot == "" {
				nextCtx.repeatedRoot = fpath
				nextCtx.repeatedJSONKey = jname
			}
			if ctx.repeatedRoot != "" && nextCtx.subtableBranch == "" && f.IsMessage && !f.IsWellKnown && !f.IsMap {
				nextCtx.subtableBranch = f.Name
				nextCtx.subtableJSONKey = jname
			}

			tag, tagged := manifest.Fields[fpath]
			if tagged {
				used[fpath] = struct{}{}
				if err := validateFieldTag(fpath, f, tag, reg); err != nil {
					errs = append(errs, err.Error())
					continue
				}
				if tag.Strategy == StrategyIgnored {
					ignored = append(ignored, fpath)
					continue
				}
				if tag.Strategy == StrategyDerived {
					derived = append(derived, fpath)
					continue
				}
				columns = append(columns, ColumnSpec{
					ProtoPath:       fpath,
					JSONPath:        jpath,
					Strategy:        tag.Strategy,
					Options:         fieldTagOptions(tag),
					RepeatedRoot:    nextCtx.repeatedRoot,
					RepeatedJSONKey: nextCtx.repeatedJSONKey,
					SubtableBranch:  nextCtx.subtableBranch,
					SubtableJSONKey: nextCtx.subtableJSONKey,
					IsMap:           f.IsMap,
				})
				continue
			}

			if f.IsMessage && !f.IsWellKnown && !f.IsMap && !f.IsRecursive {
				walk(f.Children, nextCtx)
			} else {
				untagged = append(untagged, fpath)
			}
		}
	}

	walk(tree.Fields, walkContext{})

	var stale []string
	for k := range manifest.Fields {
		if _, ok := used[k]; !ok {
			stale = append(stale, k)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		errs = append(errs, fmt.Sprintf("manifest contains unknown/unreachable proto paths: %v", stale))
	}
	if len(untagged) > 0 {
		errs = append(errs, fmt.Sprintf("fail-closed violation: %d proto field(s) lack an explicit ADR-0003 EncodingStrategy: %v", len(untagged), untagged))
	}
	if len(errs) > 0 {
		return CompiledPlan{}, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}

	return CompiledPlan{
		Profile:            manifest.Profile,
		RootShortName:      tree.RootShortName,
		Columns:            columns,
		DerivedPaths:       derived,
		IgnoredPaths:       ignored,
		VisitedProtoFields: visited,
	}, nil
}

func validateFieldTag(fpath string, f SchemaField, tag FieldTag, reg *BijectiveRegistry) error {
	if tag.Strategy == StrategyUnspecified || tag.Strategy == "" {
		return fmt.Errorf("field %q uses ENCODING_UNSPECIFIED (forbidden by ADR-0003 fail-closed policy)", fpath)
	}
	if !tag.Strategy.IsValid() {
		return fmt.Errorf("field %q has invalid strategy %q", fpath, tag.Strategy)
	}
	if tag.Strategy == StrategyIgnored || tag.Strategy == StrategyDerived {
		return nil
	}
	if tag.Strategy == StrategyBijective {
		if _, ok := reg.Lookup(tag.Codec); !ok {
			return fmt.Errorf("field %q requires registered BIJECTIVE codec, got %q", fpath, tag.Codec)
		}
	}
	if f.IsMessage && !f.IsWellKnown && !f.IsMap {
		if tag.Strategy == StrategyEnum && tag.Mode == "presence_bit" {
			return nil
		}
		return fmt.Errorf("message field %q cannot use leaf strategy %s (tag subfields, IGNORED, or ENUM mode=presence_bit)", fpath, tag.Strategy)
	}
	if f.IsMap && tag.Strategy != StrategyShreddedMap {
		return fmt.Errorf("map field %q must use SHREDDED_MAP or IGNORED, got %s", fpath, tag.Strategy)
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
