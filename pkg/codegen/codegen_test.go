package codegen

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/codecs"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

func sampleSchemaTree() projection.SchemaTree {
	return projection.SchemaTree{
		RootShortName: "TelemetryEvent",
		Fields: []projection.SchemaField{
			{Name: "event_id", JSONName: "eventId"},
			{Name: "batch_group", JSONName: "batchGroup"},
			{Name: "recorded_at", JSONName: "recordedAt", IsWellKnown: true},
			{Name: "locale", JSONName: "locale"},
			{Name: "deleted", JSONName: "deleted", IsMessage: true, Children: []projection.SchemaField{{Name: "by", JSONName: "by"}}},
			{Name: "annotations", JSONName: "annotations", IsMessage: true, IsMap: true},
			{
				Name: "readings", JSONName: "readings", IsMessage: true, IsRepeated: true,
				Children: []projection.SchemaField{
					{Name: "metric_code", JSONName: "metricCode"},
					{Name: "numeric", JSONName: "numeric", IsMessage: true, Children: []projection.SchemaField{{Name: "value", JSONName: "value"}}},
					{Name: "text", JSONName: "text", IsMessage: true, Children: []projection.SchemaField{{Name: "note", JSONName: "note"}}},
				},
			},
		},
	}
}

func TestInitManifest(t *testing.T) {
	tree := sampleSchemaTree()
	manifest, hints := InitManifest(tree, "telemetry_demo")
	require.Equal(t, "telemetry_demo", manifest.Profile)
	require.Equal(t, "TelemetryEvent", manifest.RootMessage)
	require.NotEmpty(t, hints)
	for path, tag := range manifest.Fields {
		require.Equal(t, projection.StrategyIgnored, tag.Strategy, "field %s should default to IGNORED", path)
	}
	// Scaffold MUST immediately pass fail-closed CompilePlan!
	_, err := projection.CompilePlan(tree, manifest, codecs.NewDefaultRegistry())
	require.NoError(t, err)
}

func TestGenerateGoAndPython(t *testing.T) {
	tree := sampleSchemaTree()
	manifest := projection.Manifest{
		Profile:     "telemetry_demo",
		RootMessage: "TelemetryEvent",
		Fields: map[string]projection.FieldTag{
			"event_id":               {Strategy: projection.StrategyUUID},
			"batch_group":            {Strategy: projection.StrategyBounded},
			"recorded_at":            {Strategy: projection.StrategyTimestamp},
			"locale":                 {Strategy: projection.StrategyIgnored},
			"deleted":                {Strategy: projection.StrategyEnum, Mode: "presence_bit"},
			"annotations":            {Strategy: projection.StrategyShreddedMap},
			"readings.metric_code":   {Strategy: projection.StrategyBounded},
			"readings.numeric.value": {Strategy: projection.StrategyNumeric, Precision: "f32", Required: true},
			"readings.text.note":     {Strategy: projection.StrategyTextResidual, Required: true},
		},
	}
	plan, err := projection.CompilePlan(tree, manifest, codecs.NewDefaultRegistry())
	require.NoError(t, err)

	goGen, err := GenerateGo(plan, GoGenOptions{
		PackageName: "telemetryqpp",
		ImportPath:  "github.com/stephen-mcelhose/queryable-protobuf-projections/examples/telemetry/generated/telemetryqpp",
		CLIName:     "telemetry-qpp",
		JSONRootKey: "events",
	})
	require.NoError(t, err)
	require.Contains(t, goGen.LibraryFile, "func Search(ds *projection.Dataset, flt Filter)")
	require.Contains(t, goGen.LibraryFile, "func LoadReader(r io.Reader)")
	require.Contains(t, goGen.CLIFile, "newSearchCmd()")
	require.Contains(t, goGen.CLIFile, "cmd.InOrStdin()")
	require.Contains(t, goGen.CLIFile, "cmd.OutOrStdout()")
	require.Contains(t, goGen.RunbookFile, "Operator Runbook")
	require.Contains(t, goGen.RunbookFile, "## Preconditions")
	require.Contains(t, goGen.RunbookFile, "**Expected output:**")
	require.Contains(t, goGen.RunbookFile, "**Verify:**")
	require.Contains(t, goGen.RunbookFile, "## Troubleshooting")

	pyGen, err := GeneratePython(plan, PythonGenOptions{ModuleName: "telemetry_qpp"})
	require.NoError(t, err)
	require.Contains(t, pyGen.LibraryFile, "def search(ds: dict[str, Any], flt: Filter)")
	require.Contains(t, pyGen.LibraryFile, "sys.stdin.buffer.read()")
	require.Contains(t, pyGen.CLIFile, "argparse.ArgumentParser")
}
