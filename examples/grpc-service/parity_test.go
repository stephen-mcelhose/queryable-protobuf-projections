package grpcservice_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	telemetryv1 "github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/gen/telemetryv1"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/domain"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/grpcserver"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/qppengine"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/sqlite"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/codecs"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/protoadapter"
)

type testFixture struct {
	client        telemetryv1.TelemetryServiceClient
	sampleID      string
	sampleInstU32 string
	sampleEntity  string
}

func setupFixture(t *testing.T) testFixture {
	t.Helper()
	dir := t.TempDir()
	corpusPath := filepath.Join(dir, "corpus.json")
	binPath := filepath.Join(dir, "corpus.bin")
	pkDBPath := filepath.Join(dir, "pk.db")
	idxDBPath := filepath.Join(dir, "indexed.db")

	events, sampleID, sampleEntity, sampleInst := generateTestCorpus(300)
	rawCorpus, err := json.Marshal(map[string]any{"events": events})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(corpusPath, rawCorpus, 0o600))

	// Encode QPP projection from the real telemetry.pb + manifest.json.
	manifestBytes, err := os.ReadFile("../telemetry/manifest.json")
	require.NoError(t, err)
	var manifest projection.Manifest
	require.NoError(t, json.Unmarshal(manifestBytes, &manifest))

	tree, err := protoadapter.LoadSchemaTree("../telemetry/telemetry.pb", manifest.RootMessage)
	require.NoError(t, err)
	reg := codecs.NewDefaultRegistry()
	plan, err := projection.CompilePlan(tree, manifest, reg)
	require.NoError(t, err)
	qppRes, err := projection.Encode(plan, events, reg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(binPath, qppRes.Blob, 0o600))

	// Populate both SQLite DBs.
	stats, err := sqlite.LoadCorpus(t.Context(), corpusPath, pkDBPath, idxDBPath)
	require.NoError(t, err)
	require.Equal(t, 300, stats.RecordCount)

	qppEng, err := qppengine.Load(binPath)
	require.NoError(t, err)
	sqlEng, err := sqlite.OpenEngine(idxDBPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlEng.Close() })
	hydrator, err := sqlite.OpenHydrator(pkDBPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = hydrator.Close() })

	svc, err := domain.NewService(qppEng, sqlEng, hydrator)
	require.NoError(t, err)
	srv, err := grpcserver.New(svc)
	require.NoError(t, err)

	lis := bufconn.Listen(1024 * 1024)
	g := grpc.NewServer()
	telemetryv1.RegisterTelemetryServiceServer(g, srv)
	go func() { _ = g.Serve(lis) }()
	t.Cleanup(func() {
		g.Stop()
		_ = lis.Close()
	})

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	codec, err := codecs.NewPrefixPairU32("code_pair_u32", "G", "-I", 20, 12)
	require.NoError(t, err)
	u32, err := codec.Encode(sampleInst, "")
	require.NoError(t, err)

	return testFixture{
		client:        telemetryv1.NewTelemetryServiceClient(conn),
		sampleID:      sampleID,
		sampleEntity:  sampleEntity,
		sampleInstU32: fmt.Sprintf("%d", u32),
	}
}

func TestCompareBackends_ParityAcrossAllStrategies(t *testing.T) {
	fx := setupFixture(t)
	minTemp := 70.0

	type testCase struct {
		name   string
		filter *telemetryv1.EventFilter
	}

	testCases := []testCase{
		{
			name:   "MUST match primary key UUID lookup",
			filter: &telemetryv1.EventFilter{EventIds: []string{fx.sampleID}, IncludeDeleted: true},
		},
		{
			name:   "MUST match embedded entity ENUM + BOUNDED",
			filter: &telemetryv1.EventFilter{EntitySources: []string{"RACK"}, EntityIds: []string{fx.sampleEntity}},
		},
		{
			name:   "MUST match grouping factor BOUNDED excluding deleted",
			filter: &telemetryv1.EventFilter{BatchGroups: []string{"RUN-2026-W10"}},
		},
		{
			name:   "MUST match soft-delete presence bit with include_deleted",
			filter: &telemetryv1.EventFilter{BatchGroups: []string{"RUN-2026-W10"}, IncludeDeleted: true},
		},
		{
			name:   "MUST match BIJECTIVE group_instance packed u32",
			filter: &telemetryv1.EventFilter{GroupInstances: []string{fx.sampleInstU32}},
		},
		{
			name: "MUST match TIMESTAMP window",
			filter: &telemetryv1.EventFilter{
				RecordedAtAfter:  "2026-03-03T00:00:00Z",
				RecordedAtBefore: "2026-03-06T00:00:00Z",
			},
		},
		{
			name: "MUST match SHREDDED_MAP key presence and k=v",
			filter: &telemetryv1.EventFilter{
				AnnotationKeys: []string{"tier"},
				AnnotationKv:   map[string]string{"env": "prod"},
			},
		},
		{
			name: "MUST match repeated child NUMERIC range with metric_code",
			filter: &telemetryv1.EventFilter{
				ReadingsMetricCodes:     []string{"TEMP_C"},
				ReadingsNumericValueMin: &minTemp,
			},
		},
		{
			name:   "MUST match repeated child categorical BOUNDED",
			filter: &telemetryv1.EventFilter{ReadingsCategoricalLabels: []string{"CRIT"}},
		},
		{
			name:   "MUST match TEXT_RESIDUAL substring search",
			filter: &telemetryv1.EventFilter{ReadingsTextNoteContains: "spike"},
		},
		{
			name: "MUST match compound multi-strategy filter",
			filter: &telemetryv1.EventFilter{
				EntitySources:            []string{"RACK"},
				AnnotationKv:             map[string]string{"env": "prod"},
				ReadingsTextNoteContains: "spike",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := fx.client.CompareBackends(t.Context(), &telemetryv1.CompareBackendsRequest{
				Filter: tc.filter,
				Limit:  5,
			})
			require.NoError(t, err)
			require.True(t, resp.GetParityExact(),
				"QPP (%d) vs SQLite (%d) mismatch", resp.GetQpp().GetTotalMatched(), resp.GetSqlite().GetTotalMatched())
			require.Equal(t, resp.GetQpp().GetTotalMatched(), resp.GetSqlite().GetTotalMatched())
			require.Positive(t, resp.GetQpp().GetTotalMatched(), "test filter should match >=1 row")
		})
	}
}

func TestSearchAndHydrate_FullRecordIncludesIgnoredFields(t *testing.T) {
	fx := setupFixture(t)

	resp, err := fx.client.SearchEvents(t.Context(), &telemetryv1.SearchEventsRequest{
		Filter:  &telemetryv1.EventFilter{EventIds: []string{fx.sampleID}, IncludeDeleted: true},
		Backend: telemetryv1.Backend_BACKEND_QPP,
		View:    telemetryv1.ResponseView_RESPONSE_VIEW_FULL,
		Limit:   5,
	})
	require.NoError(t, err)
	require.Equal(t, int32(1), resp.GetTotalMatched())
	require.Len(t, resp.GetEventsJson(), 1)

	var hydrated map[string]any
	require.NoError(t, json.Unmarshal(resp.GetEventsJson()[0], &hydrated))
	require.Equal(t, fx.sampleID, hydrated["eventId"])
	require.Equal(t, "en-US", hydrated["locale"], "PK hydration MUST restore IGNORED fields")

	got, err := fx.client.GetEvent(t.Context(), &telemetryv1.GetEventRequest{EventId: fx.sampleID})
	require.NoError(t, err)
	require.Equal(t, resp.GetEventsJson()[0], got.GetEventJson())

	_, err = fx.client.GetEvent(t.Context(), &telemetryv1.GetEventRequest{EventId: "00000000-0000-4000-8000-000000000000"})
	require.Error(t, err)
	require.Equal(t, codes.NotFound, status.Code(err))
}

func generateTestCorpus(n int) ([]map[string]any, string, string, string) {
	rng := rand.New(rand.NewSource(99))
	sources := []string{"RACK", "EDGE", "GATEWAY"}
	batches := []string{"RUN-2026-W09", "RUN-2026-W10"}
	envs := []string{"prod", "staging"}
	catLabels := []string{"OK", "WARN", "CRIT"}
	notes := []string{"Thermal spike detected", "Routine calibration"}
	baseTime := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	events := make([]map[string]any, 0, n)
	var sampleID, sampleEntity, sampleInst string

	for i := 0; i < n; i++ {
		uuid := fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x",
			rng.Uint32(), rng.Uint32()&0xFFFF, rng.Uint32()&0x0FFF, rng.Uint32()&0x0FFF, rng.Uint64()&0xFFFFFFFFFFFF)
		classID := 1000 + (i % 10)
		instID := 1 + (i % 4)
		instStr := fmt.Sprintf("G%d-I%d", classID, instID)
		src := sources[i%len(sources)]
		entID := fmt.Sprintf("S-%04d", i%30)
		ts := baseTime.Add(time.Duration(i*30) * time.Minute)

		anns := map[string]any{"env": envs[i%len(envs)], "region": "us-east-1"}
		if i%5 == 0 {
			anns["tier"] = "gold"
		}
		temp := 20.0 + float64(i%80)
		readings := []any{
			map[string]any{"metricCode": "TEMP_C", "numeric": map[string]any{"value": float32(temp), "unit": "celsius"}},
			map[string]any{"metricCode": "STATUS", "categorical": map[string]any{"label": catLabels[i%len(catLabels)]}},
		}
		if i%4 == 0 {
			readings = append(readings, map[string]any{"metricCode": "OPS_NOTE", "text": map[string]any{"note": notes[i%len(notes)]}})
		}

		rec := map[string]any{
			"eventId":       uuid,
			"batchGroup":    batches[i%len(batches)],
			"groupInstance": instStr,
			"groupClass":    fmt.Sprintf("G%d", classID),
			"recordedAt":    ts.Format(time.RFC3339),
			"entity":        map[string]any{"source": src, "id": entID, "displayName": "Rack " + entID},
			"annotations":   anns,
			"readings":      readings,
			"locale":        "en-US",
		}
		if i%15 == 0 {
			rec["deleted"] = map[string]any{"userId": "ops", "reason": "test", "at": ts.Format(time.RFC3339)}
		}
		if i == 3 {
			sampleID, sampleEntity, sampleInst = uuid, entID, instStr
		}
		events = append(events, rec)
	}
	return events, sampleID, sampleEntity, sampleInst
}
