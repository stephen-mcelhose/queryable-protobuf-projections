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
	fields := make(map[string]projection.FieldTag)
	var hints []FieldHint

	var walk func(sfields []projection.SchemaField, prefix string)
	walk = func(sfields []projection.SchemaField, prefix string) {
		for _, f := range sfields {
			path := f.Name
			if prefix != "" {
				path = prefix + "." + f.Name
			}
			if f.IsMap {
				fields[path] = projection.FieldTag{Strategy: projection.StrategyIgnored}
				hints = append(hints, FieldHint{
					ProtoPath:         path,
					SuggestedStrategy: string(projection.StrategyShreddedMap),
					Reason:            "protobuf map<k,v> (query by key or key=value)",
				})
				continue
			}
			if f.IsWellKnown {
				fields[path] = projection.FieldTag{Strategy: projection.StrategyIgnored}
				hints = append(hints, FieldHint{
					ProtoPath:         path,
					SuggestedStrategy: string(projection.StrategyTimestamp),
					Reason:            "well-known timestamp/scalar wrapper",
				})
				continue
			}
			if f.IsMessage && !f.IsRecursive && len(f.Children) > 0 {
				if f.Name == "deleted" {
					fields[path] = projection.FieldTag{Strategy: projection.StrategyIgnored}
					hints = append(hints, FieldHint{
						ProtoPath:         path,
						SuggestedStrategy: "ENUM (mode=presence_bit)",
						Reason:            "soft-delete sub-message (1 bit/row)",
					})
					continue
				}
				walk(f.Children, path)
				continue
			}
			fields[path] = projection.FieldTag{Strategy: projection.StrategyIgnored}
			sug, reason := suggestStrategy(path, f.Name)
			hints = append(hints, FieldHint{
				ProtoPath:         path,
				SuggestedStrategy: sug,
				Reason:            reason,
			})
		}
	}

	walk(tree.Fields, "")
	sort.Slice(hints, func(i, j int) bool { return hints[i].ProtoPath < hints[j].ProtoPath })

	return projection.Manifest{
		Profile:     profile,
		RootMessage: tree.RootShortName,
		Fields:      fields,
	}, hints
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
