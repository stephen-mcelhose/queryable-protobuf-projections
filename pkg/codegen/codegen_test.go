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
			{Name: "sensor_name", JSONName: "sensorName"},
			{Name: "group_instance", JSONName: "groupInstance"},
			{Name: "reading_value", JSONName: "readingValue"},
			{Name: "status", JSONName: "status"},
			{Name: "user_note", JSONName: "userNote"},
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

func TestInitManifest_ScaffoldContracts(t *testing.T) {
	tree := sampleSchemaTree()

	type testCase struct {
		name        string
		profile     string
		wantProfile string
		wantRootMsg string
		assertHints func(t *testing.T, hints []FieldHint)
		assertTags  func(t *testing.T, tags map[string]projection.FieldTag)
	}

	testCases := []testCase{
		{
			name:        "MUST scaffold fail-closed IGNORED manifest and accurate strategy hints",
			profile:     "telemetry_demo",
			wantProfile: "telemetry_demo",
			wantRootMsg: "TelemetryEvent",
			assertHints: func(t *testing.T, hints []FieldHint) {
				hintMap := make(map[string]FieldHint)
				for _, h := range hints {
					hintMap[h.ProtoPath] = h
				}
				require.Equal(t, string(projection.StrategyUUID), hintMap["event_id"].SuggestedStrategy)
				require.Equal(t, string(projection.StrategyTimestamp), hintMap["recorded_at"].SuggestedStrategy)
				require.Equal(t, "ENUM (mode=presence_bit)", hintMap["deleted"].SuggestedStrategy)
				require.Equal(t, string(projection.StrategyShreddedMap), hintMap["annotations"].SuggestedStrategy)
				require.Equal(t, "NUMERIC (precision=f32)", hintMap["reading_value"].SuggestedStrategy)
				require.Equal(t, string(projection.StrategyEnum), hintMap["status"].SuggestedStrategy)
				require.Equal(t, string(projection.StrategyTextResidual), hintMap["user_note"].SuggestedStrategy)
				require.Equal(t, "BIJECTIVE (or BOUNDED)", hintMap["group_instance"].SuggestedStrategy)
			},
			assertTags: func(t *testing.T, tags map[string]projection.FieldTag) {
				for path, tag := range tags {
					require.Equal(t, projection.StrategyIgnored, tag.Strategy, "field %s should default to IGNORED", path)
				}
			},
		},
		{
			name:        "MUST default profile name derived from root message when empty",
			profile:     "",
			wantProfile: "telemetryevent_projection",
			wantRootMsg: "TelemetryEvent",
			assertHints: func(t *testing.T, hints []FieldHint) {
				require.NotEmpty(t, hints)
			},
			assertTags: func(t *testing.T, tags map[string]projection.FieldTag) {
				require.NotEmpty(t, tags)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			manifest, hints := InitManifest(tree, tc.profile)
			require.Equal(t, tc.wantProfile, manifest.Profile)
			require.Equal(t, tc.wantRootMsg, manifest.RootMessage)
			if tc.assertHints != nil {
				tc.assertHints(t, hints)
			}
			if tc.assertTags != nil {
				tc.assertTags(t, manifest.Fields)
			}
			// Scaffold MUST immediately pass fail-closed CompilePlan!
			_, err := projection.CompilePlan(tree, manifest, codecs.NewDefaultRegistry())
			require.NoError(t, err)
		})
	}
}

func TestGenerateGo_SpecContracts(t *testing.T) {
	tree := sampleSchemaTree()
	manifest := projection.Manifest{
		Profile:     "telemetry_demo",
		RootMessage: "TelemetryEvent",
		Fields: map[string]projection.FieldTag{
			"event_id":               {Strategy: projection.StrategyUUID},
			"batch_group":            {Strategy: projection.StrategyBounded},
			"sensor_name":            {Strategy: projection.StrategyBounded},
			"group_instance":         {Strategy: projection.StrategyIgnored},
			"reading_value":          {Strategy: projection.StrategyIgnored},
			"status":                 {Strategy: projection.StrategyIgnored},
			"user_note":              {Strategy: projection.StrategyIgnored},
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

	type testCase struct {
		name       string
		opts       GoGenOptions
		assertSpec func(t *testing.T, res GeneratedGo)
	}

	testCases := []testCase{
		{
			name: "MUST render formatted Go library, Cobra CLI with stdin/stdout, and runbook with verification sections",
			opts: GoGenOptions{
				PackageName: "telemetryqpp",
				ImportPath:  "github.com/stephen-mcelhose/queryable-protobuf-projections/examples/telemetry/generated/telemetryqpp",
				CLIName:     "telemetry-qpp",
				JSONRootKey: "events",
			},
			assertSpec: func(t *testing.T, res GeneratedGo) {
				// Library contracts
				require.Contains(t, res.LibraryFile, "package telemetryqpp")
				require.Contains(t, res.LibraryFile, "func Search(ds *projection.Dataset, flt Filter)")
				require.Contains(t, res.LibraryFile, "func LoadReader(r io.Reader)")

				// CLI contracts
				require.Contains(t, res.CLIFile, "newSearchCmd()")
				require.Contains(t, res.CLIFile, "cmd.InOrStdin()")
				require.Contains(t, res.CLIFile, "cmd.OutOrStdout()")
				require.Contains(t, res.CLIFile, "cmd.ErrOrStderr()")

				// Runbook contracts
				require.Contains(t, res.RunbookFile, "Operator Runbook")
				require.Contains(t, res.RunbookFile, "## Preconditions")
				require.Contains(t, res.RunbookFile, "**Expected output:**")
				require.Contains(t, res.RunbookFile, "**Verify:**")
				require.Contains(t, res.RunbookFile, "## Troubleshooting")
			},
		},
		{
			name: "MUST provide sensible defaults for package name, CLI name, and json key when omitted",
			opts: GoGenOptions{},
			assertSpec: func(t *testing.T, res GeneratedGo) {
				require.Contains(t, res.LibraryFile, "package telemetrydemo")
				require.Contains(t, res.CLIFile, "telemetry-demo")
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := GenerateGo(plan, tc.opts)
			require.NoError(t, err)
			tc.assertSpec(t, res)
		})
	}
}

func TestGeneratePython_SpecContracts(t *testing.T) {
	tree := sampleSchemaTree()
	manifest := projection.Manifest{
		Profile:     "telemetry_demo",
		RootMessage: "TelemetryEvent",
		Fields: map[string]projection.FieldTag{
			"event_id":               {Strategy: projection.StrategyUUID},
			"batch_group":            {Strategy: projection.StrategyBounded},
			"sensor_name":            {Strategy: projection.StrategyBounded},
			"group_instance":         {Strategy: projection.StrategyIgnored},
			"reading_value":          {Strategy: projection.StrategyIgnored},
			"status":                 {Strategy: projection.StrategyIgnored},
			"user_note":              {Strategy: projection.StrategyIgnored},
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

	type testCase struct {
		name       string
		opts       PythonGenOptions
		assertSpec func(t *testing.T, res GeneratedPython)
	}

	testCases := []testCase{
		{
			name: "MUST render typed Python library module and thin argparse CLI",
			opts: PythonGenOptions{ModuleName: "telemetry_qpp"},
			assertSpec: func(t *testing.T, res GeneratedPython) {
				require.Contains(t, res.LibraryFile, "def search(ds: dict[str, Any], flt: Filter)")
				require.Contains(t, res.LibraryFile, "sys.stdin.buffer.read()")
				require.Contains(t, res.CLIFile, "argparse.ArgumentParser")
				require.Contains(t, res.CLIFile, "telemetry_qpp")
			},
		},
		{
			name: "MUST default module name derived from profile when omitted",
			opts: PythonGenOptions{},
			assertSpec: func(t *testing.T, res GeneratedPython) {
				require.Contains(t, res.CLIFile, "telemetry_demo")
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := GeneratePython(plan, tc.opts)
			require.NoError(t, err)
			tc.assertSpec(t, res)
		})
	}
}
