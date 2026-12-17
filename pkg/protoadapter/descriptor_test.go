package protoadapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/codecs"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

func TestLoadSchemaTree_TelemetryDemo(t *testing.T) {
	descPath := filepath.Join("..", "..", "examples", "telemetry", "telemetry.pb")
	manifestPath := filepath.Join("..", "..", "examples", "telemetry", "manifest.json")

	tree, err := LoadSchemaTree(descPath, "TelemetryEvent")
	require.NoError(t, err)
	require.Equal(t, "TelemetryEvent", tree.RootShortName)

	raw, err := os.ReadFile(manifestPath)
	require.NoError(t, err)

	var manifest projection.Manifest
	require.NoError(t, json.Unmarshal(raw, &manifest))

	plan, err := projection.CompilePlan(tree, manifest, codecs.NewDefaultRegistry())
	require.NoError(t, err)
	require.Equal(t, 46, plan.VisitedProtoFields)
	require.Equal(t, 12, len(plan.Columns))
	require.Equal(t, []string{"group_class"}, plan.DerivedPaths)
	require.Equal(t, 28, len(plan.IgnoredPaths))
}
