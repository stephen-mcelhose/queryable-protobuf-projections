package codegen

import (
	"sort"
	"strings"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// FieldHint summarizes one discovered proto field and a suggested ADR-0003 strategy.
type FieldHint struct {
	ProtoPath         string
	SuggestedStrategy string
	Reason            string
}

// InitManifest walks a SchemaTree and generates a fail-closed Manifest with every
// discoverable leaf/map field pre-populated as IGNORED, plus strategy hints for the author.
func InitManifest(tree projection.SchemaTree, profile string) (projection.Manifest, []FieldHint) {
	if profile == "" {
		profile = strings.ToLower(tree.RootShortName) + "_projection"
	}
	sc := &scaffoldCollector{fields: make(map[string]projection.FieldTag)}
	sc.walk(tree.Fields, "")
	sort.Slice(sc.hints, func(i, j int) bool { return sc.hints[i].ProtoPath < sc.hints[j].ProtoPath })

	return projection.Manifest{
		Profile:     profile,
		RootMessage: tree.RootShortName,
		Fields:      sc.fields,
	}, sc.hints
}

type scaffoldCollector struct {
	fields map[string]projection.FieldTag
	hints  []FieldHint
}

func (sc *scaffoldCollector) walk(sfields []projection.SchemaField, prefix string) {
	for _, f := range sfields {
		path := joinProtoPath(prefix, f.Name)
		if sc.shouldRecurse(f) {
			sc.walk(f.Children, path)
			continue
		}
		sc.addLeafHint(path, f)
	}
}

func (sc *scaffoldCollector) shouldRecurse(f projection.SchemaField) bool {
	return f.IsMessage && !f.IsMap && !f.IsWellKnown && !f.IsRecursive && len(f.Children) > 0 && f.Name != "deleted"
}

func (sc *scaffoldCollector) addLeafHint(path string, f projection.SchemaField) {
	sc.fields[path] = projection.FieldTag{Strategy: projection.StrategyIgnored}
	sug, reason := classifyLeafHint(path, f)
	sc.hints = append(sc.hints, FieldHint{
		ProtoPath:         path,
		SuggestedStrategy: sug,
		Reason:            reason,
	})
}

func classifyLeafHint(path string, f projection.SchemaField) (string, string) {
	switch {
	case f.IsMap:
		return string(projection.StrategyShreddedMap), "protobuf map<k,v> (query by key or key=value)"
	case f.IsWellKnown:
		return string(projection.StrategyTimestamp), "well-known timestamp/scalar wrapper"
	case f.IsMessage && f.Name == "deleted":
		return "ENUM (mode=presence_bit)", "soft-delete sub-message (1 bit/row)"
	default:
		return suggestStrategy(path, f.Name)
	}
}

func joinProtoPath(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

func suggestStrategy(path string, name string) (string, string) {
	lower := strings.ToLower(name)
	switch {
	case lower == "id" && !strings.Contains(path, "."), strings.HasSuffix(lower, "_uuid"), strings.HasSuffix(lower, "event_id"):
		return string(projection.StrategyUUID), "16-byte primary key back-pointer with O(1) lookup"
	case strings.HasSuffix(lower, "_at") || strings.HasSuffix(lower, "_time") || lower == "timestamp":
		return string(projection.StrategyTimestamp), "8-byte microsecond epoch for range queries"
	case strings.Contains(lower, "note") || strings.Contains(lower, "comment") || strings.Contains(lower, "text"):
		return string(projection.StrategyTextResidual), "short free-text field (substring search / Pass 2)"
	case strings.Contains(lower, "value") || strings.Contains(lower, "score") || strings.Contains(lower, "amount"):
		return "NUMERIC (precision=f32)", "numeric measurement for range / aggregation"
	case strings.Contains(lower, "source") || strings.Contains(lower, "status") || strings.Contains(lower, "type"):
		return string(projection.StrategyEnum), "low-cardinality enum / categorical value"
	case strings.Contains(lower, "instance"):
		return "BIJECTIVE (or BOUNDED)", "grammar-constrained ID candidate for bit-packing"
	default:
		return string(projection.StrategyBounded), "dictionary-coded string (or keep IGNORED)"
	}
}
