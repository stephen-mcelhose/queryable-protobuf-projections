package protoadapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/codecs"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

func strPtr(s string) *string { return &s }
func optPtr[T any](v T) *T    { return &v }

func buildSyntheticDescriptorSet(t *testing.T) []byte {
	t.Helper()
	fds := &descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:    strPtr("corp/deep.proto"),
				Package: strPtr("corp.deep.v1"),
				MessageType: []*descriptorpb.DescriptorProto{
					{
						Name: strPtr("Outer"),
						NestedType: []*descriptorpb.DescriptorProto{
							{
								Name: strPtr("Middle"),
								NestedType: []*descriptorpb.DescriptorProto{
									{
										Name: strPtr("Inner"),
										Field: []*descriptorpb.FieldDescriptorProto{
											{
												Name:     strPtr("secret_code"),
												JsonName: strPtr("secretCode"),
												Type:     optPtr(descriptorpb.FieldDescriptorProto_TYPE_STRING),
												Label:    optPtr(descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
											},
										},
									},
								},
								Field: []*descriptorpb.FieldDescriptorProto{
									{
										Name:     strPtr("inner_node"),
										JsonName: strPtr("innerNode"),
										Type:     optPtr(descriptorpb.FieldDescriptorProto_TYPE_MESSAGE),
										TypeName: strPtr(".corp.deep.v1.Outer.Middle.Inner"),
										Label:    optPtr(descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
									},
								},
							},
						},
						Field: []*descriptorpb.FieldDescriptorProto{
							{
								Name:     strPtr("middle_node"),
								JsonName: strPtr("middleNode"),
								Type:     optPtr(descriptorpb.FieldDescriptorProto_TYPE_MESSAGE),
								TypeName: strPtr(".corp.deep.v1.Outer.Middle"),
								Label:    optPtr(descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
							},
						},
					},
					{
						Name: strPtr("Node"),
						Field: []*descriptorpb.FieldDescriptorProto{
							{
								Name:     strPtr("id"),
								JsonName: strPtr("id"),
								Type:     optPtr(descriptorpb.FieldDescriptorProto_TYPE_STRING),
								Label:    optPtr(descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
							},
							{
								Name:     strPtr("parent"),
								JsonName: strPtr("parent"),
								Type:     optPtr(descriptorpb.FieldDescriptorProto_TYPE_MESSAGE),
								TypeName: strPtr(".corp.deep.v1.Node"),
								Label:    optPtr(descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
							},
						},
					},
					{
						Name: strPtr("WKTContainer"),
						Field: []*descriptorpb.FieldDescriptorProto{
							{
								Name:     strPtr("ts"),
								JsonName: strPtr("ts"),
								Type:     optPtr(descriptorpb.FieldDescriptorProto_TYPE_MESSAGE),
								TypeName: strPtr(".google.protobuf.Timestamp"),
								Label:    optPtr(descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
							},
							{
								Name:     strPtr("duration"),
								JsonName: strPtr("duration"),
								Type:     optPtr(descriptorpb.FieldDescriptorProto_TYPE_MESSAGE),
								TypeName: strPtr(".google.protobuf.Duration"),
								Label:    optPtr(descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
							},
							{
								Name:     strPtr("date"),
								JsonName: strPtr("date"),
								Type:     optPtr(descriptorpb.FieldDescriptorProto_TYPE_MESSAGE),
								TypeName: strPtr(".google.type.Date"),
								Label:    optPtr(descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
							},
						},
					},
				},
			},
			{
				Name:    strPtr("other/duplicate.proto"),
				Package: strPtr("other.pkg"),
				MessageType: []*descriptorpb.DescriptorProto{
					{
						Name: strPtr("Node"),
						Field: []*descriptorpb.FieldDescriptorProto{
							{
								Name:     strPtr("other_id"),
								JsonName: strPtr("otherId"),
								Type:     optPtr(descriptorpb.FieldDescriptorProto_TYPE_STRING),
								Label:    optPtr(descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL),
							},
						},
					},
				},
			},
		},
	}
	raw, err := proto.Marshal(fds)
	require.NoError(t, err)
	return raw
}

func TestLoadSchemaTree_GuardsAndErrors(t *testing.T) {
	type testCase struct {
		name        string
		descPath    string
		rootMessage string
		wantErr     string
	}

	testCases := []testCase{
		{
			name:        "MUST error when descriptorPath is empty",
			descPath:    "",
			rootMessage: "TelemetryEvent",
			wantErr:     "descriptorPath must not be empty",
		},
		{
			name:        "MUST error when rootMessage is empty",
			descPath:    "some/path.pb",
			rootMessage: "",
			wantErr:     "rootMessage must not be empty",
		},
		{
			name:        "MUST error when descriptor file does not exist",
			descPath:    "nonexistent/file.pb",
			rootMessage: "TelemetryEvent",
			wantErr:     "read descriptor set",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadSchemaTree(tc.descPath, tc.rootMessage)
			require.Error(t, err)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestParseSchemaTree_ValidationAndRootResolution(t *testing.T) {
	syntheticBytes := buildSyntheticDescriptorSet(t)

	type testCase struct {
		name          string
		raw           []byte
		rootMessage   string
		wantShortName string
		wantErr       string
	}

	testCases := []testCase{
		{
			name:        "MUST error when raw bytes are not valid protobuf FileDescriptorSet",
			raw:         []byte("not a protobuf descriptor set"),
			rootMessage: "Outer",
			wantErr:     "unmarshal FileDescriptorSet",
		},
		{
			name:        "MUST error when rootMessage is not found in FileDescriptorSet",
			raw:         syntheticBytes,
			rootMessage: "NonExistentMessage",
			wantErr:     "root_message \"NonExistentMessage\" not found",
		},
		{
			name:        "MUST error with sorted candidate list when rootMessage is ambiguous across packages",
			raw:         syntheticBytes,
			rootMessage: "Node",
			wantErr:     "ambiguous root_message \"Node\": matched 2 candidate messages: [.corp.deep.v1.Node .other.pkg.Node]",
		},
		{
			name:          "MUST resolve exact fully-qualified rootMessage name",
			raw:           syntheticBytes,
			rootMessage:   ".corp.deep.v1.Node",
			wantShortName: "Node",
		},
		{
			name:          "MUST resolve unique rootMessage suffix",
			raw:           syntheticBytes,
			rootMessage:   "Outer",
			wantShortName: "Outer",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tree, err := ParseSchemaTree(tc.raw, tc.rootMessage)
			if tc.wantErr != "" {
				require.Error(t, err)
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantShortName, tree.RootShortName)
		})
	}
}

func TestParseSchemaTree_DeepNestingAndCycleDetection(t *testing.T) {
	syntheticBytes := buildSyntheticDescriptorSet(t)

	t.Run("MUST index and traverse arbitrary 3-level nested messages Outer.Middle.Inner", func(t *testing.T) {
		tree, err := ParseSchemaTree(syntheticBytes, "Outer")
		require.NoError(t, err)
		require.Equal(t, "Outer", tree.RootShortName)
		require.Len(t, tree.Fields, 1)

		middle := tree.Fields[0]
		require.Equal(t, "middle_node", middle.Name)
		require.True(t, middle.IsMessage)
		require.Len(t, middle.Children, 1)

		inner := middle.Children[0]
		require.Equal(t, "inner_node", inner.Name)
		require.True(t, inner.IsMessage)
		require.Len(t, inner.Children, 1)

		secret := inner.Children[0]
		require.Equal(t, "secret_code", secret.Name)
		require.Equal(t, "secretCode", secret.JSONName)
		require.False(t, secret.IsMessage)
	})

	t.Run("MUST terminate recursion on self-referential graph protos with IsRecursive true", func(t *testing.T) {
		tree, err := ParseSchemaTree(syntheticBytes, ".corp.deep.v1.Node")
		require.NoError(t, err)
		require.Equal(t, "Node", tree.RootShortName)
		require.Len(t, tree.Fields, 2)

		parent := tree.Fields[1]
		require.Equal(t, "parent", parent.Name)
		require.True(t, parent.IsMessage)
		require.True(t, parent.IsRecursive)
		require.Empty(t, parent.Children)
	})

	t.Run("MUST classify Google Well-Known Types as leaf IsWellKnown true without recursing", func(t *testing.T) {
		tree, err := ParseSchemaTree(syntheticBytes, "WKTContainer")
		require.NoError(t, err)
		require.Equal(t, "WKTContainer", tree.RootShortName)
		require.Len(t, tree.Fields, 3)

		for _, f := range tree.Fields {
			require.True(t, f.IsMessage, "field %q must be message", f.Name)
			require.True(t, f.IsWellKnown, "field %q must be well-known", f.Name)
			require.Empty(t, f.Children, "field %q must not recurse children", f.Name)
		}
	})
}

func TestLoadSchemaTree_TelemetryProtosetEndToEnd(t *testing.T) {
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
	require.Equal(t, 51, plan.VisitedProtoFields)
	require.Equal(t, 12, len(plan.Columns))
	require.Equal(t, []string{"group_class"}, plan.DerivedPaths)
	require.Equal(t, 31, len(plan.IgnoredPaths))
}
