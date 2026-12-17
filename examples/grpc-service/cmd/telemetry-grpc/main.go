package main

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	telemetryv1 "github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/gen/telemetryv1"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/domain"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/grpcserver"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/qppengine"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/sqlite"
)

func main() {
	root := &cobra.Command{
		Use:   "telemetry-grpc",
		Short: "Dual-mode QPP + SQLite gRPC reference service for TelemetryEvent",
		Long: "Demonstrates serving the same 12 TelemetryEvent access patterns over gRPC using:\n" +
			"  1) QPP in-process binary projection + PK-only SQLite hydration (recommended production pattern)\n" +
			"  2) Normalized relational SQLite tables + secondary indexes (baseline for parity, size, and latency comparison)",
	}
	root.AddCommand(newLoadCmd(), newServeCmd(), newSearchCmd(), newGetCmd(), newCompareCmd())
	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}

func newLoadCmd() *cobra.Command {
	var inputJSON, pkDB, indexedDB string
	cmd := &cobra.Command{
		Use:   "load",
		Short: "Load TelemetryEvent JSON corpus into PK-only and indexed relational SQLite DBs",
		Example: "  telemetry-grpc load \\\n" +
			"    --input ../telemetry/out/telemetry_10000.json \\\n" +
			"    --pk-db out/telemetry_pk.db \\\n" +
			"    --indexed-db out/telemetry_indexed.db",
		RunE: func(cmd *cobra.Command, _ []string) error {
			stats, err := sqlite.LoadCorpus(cmd.Context(), inputJSON, pkDB, indexedDB)
			if err != nil {
				return err
			}
			fmt.Printf("Loaded N=%d records in %s\n", stats.RecordCount, stats.Elapsed.Round(1e6))
			fmt.Printf("  PK-only DB (System of Record, 0 secondary indexes): %s (%d B, %.1f B/rec)\n",
				pkDB, stats.PKDBBytes, float64(stats.PKDBBytes)/float64(stats.RecordCount))
			fmt.Printf("  Indexed relational DB (3 tables, 12 indexes):       %s (%d B, %.1f B/rec)\n",
				indexedDB, stats.IndexedDBBytes, float64(stats.IndexedDBBytes)/float64(stats.RecordCount))
			return nil
		},
	}
	cmd.Flags().StringVar(&inputJSON, "input", "../telemetry/out/telemetry_10000.json", "Path to TelemetryEvent JSON corpus")
	cmd.Flags().StringVar(&pkDB, "pk-db", "out/telemetry_pk.db", "Output path for PK-only SQLite DB")
	cmd.Flags().StringVar(&indexedDB, "indexed-db", "out/telemetry_indexed.db", "Output path for normalized indexed SQLite DB")
	return cmd
}

func newServeCmd() *cobra.Command {
	var binPath, pkDB, indexedDB, addr string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the TelemetryService gRPC server",
		Example: "  telemetry-grpc serve \\\n" +
			"    --bin ../telemetry/out/telemetry_10000.bin \\\n" +
			"    --pk-db out/telemetry_pk.db \\\n" +
			"    --indexed-db out/telemetry_indexed.db \\\n" +
			"    --addr 127.0.0.1:50051",
		RunE: func(cmd *cobra.Command, _ []string) error {
			qppEng, err := qppengine.Load(binPath)
			if err != nil {
				return err
			}
			sqlEng, err := sqlite.OpenEngine(indexedDB)
			if err != nil {
				return err
			}
			defer sqlEng.Close()
			hydrator, err := sqlite.OpenHydrator(pkDB)
			if err != nil {
				return err
			}
			defer hydrator.Close()

			svc, err := domain.NewService(qppEng, sqlEng, hydrator)
			if err != nil {
				return err
			}
			srv, err := grpcserver.New(svc)
			if err != nil {
				return err
			}

			lis, err := net.Listen("tcp", addr)
			if err != nil {
				return err
			}
			g := grpc.NewServer()
			telemetryv1.RegisterTelemetryServiceServer(g, srv)

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			go func() {
				<-ctx.Done()
				g.GracefulStop()
			}()

			fmt.Printf("TelemetryService gRPC listening on %s (qpp=%s, pk_db=%s, indexed_db=%s)\n",
				lis.Addr().String(), binPath, pkDB, indexedDB)
			return g.Serve(lis)
		},
	}
	cmd.Flags().StringVar(&binPath, "bin", "../telemetry/out/telemetry_10000.bin", "Path to QPP .bin projection")
	cmd.Flags().StringVar(&pkDB, "pk-db", "out/telemetry_pk.db", "Path to PK-only SQLite DB")
	cmd.Flags().StringVar(&indexedDB, "indexed-db", "out/telemetry_indexed.db", "Path to indexed relational SQLite DB")
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:50051", "TCP listen address")
	return cmd
}

type filterFlags struct {
	eventIDs        []string
	batchGroups     []string
	groupInstances  []string
	entitySources   []string
	entityIDs       []string
	recordedAfter   string
	recordedBefore  string
	includeDeleted  bool
	annotationKeys  []string
	annotationKVRaw []string
	metricCodes     []string
	numericMin      float64
	numericMax      float64
	catLabels       []string
	textContains    string
}

func bindFilterFlags(cmd *cobra.Command, f *filterFlags) {
	cmd.Flags().StringSliceVar(&f.eventIDs, "event-id", nil, "Filter by event_id UUID")
	cmd.Flags().StringSliceVar(&f.batchGroups, "batch-group", nil, "Filter by batch_group")
	cmd.Flags().StringSliceVar(&f.groupInstances, "group-instance", nil, "Filter by group_instance (raw G<n>-I<m> or packed u32)")
	cmd.Flags().StringSliceVar(&f.entitySources, "entity-source", nil, "Filter by entity.source")
	cmd.Flags().StringSliceVar(&f.entityIDs, "entity-id", nil, "Filter by entity.id")
	cmd.Flags().StringVar(&f.recordedAfter, "recorded-at-after", "", "RFC3339 inclusive lower bound")
	cmd.Flags().StringVar(&f.recordedBefore, "recorded-at-before", "", "RFC3339 exclusive upper bound")
	cmd.Flags().BoolVar(&f.includeDeleted, "include-deleted", false, "Include soft-deleted events")
	cmd.Flags().StringSliceVar(&f.annotationKeys, "annotations-key", nil, "Filter by annotation key presence (OR)")
	cmd.Flags().StringSliceVar(&f.annotationKVRaw, "annotations", nil, "Filter by annotation key=value")
	cmd.Flags().StringSliceVar(&f.metricCodes, "readings-metric-code", nil, "Filter by readings.metric_code")
	cmd.Flags().Float64Var(&f.numericMin, "readings-numeric-value-min", 0, "Minimum readings.numeric.value")
	cmd.Flags().Float64Var(&f.numericMax, "readings-numeric-value-max", 0, "Maximum readings.numeric.value")
	cmd.Flags().StringSliceVar(&f.catLabels, "readings-categorical-label", nil, "Filter by readings.categorical.label")
	cmd.Flags().StringVar(&f.textContains, "readings-text-note-contains", "", "Substring match on readings.text.note")
}

func (f *filterFlags) toProto(cmd *cobra.Command) *telemetryv1.EventFilter {
	pf := &telemetryv1.EventFilter{
		EventIds:                  f.eventIDs,
		BatchGroups:               f.batchGroups,
		GroupInstances:            f.groupInstances,
		EntitySources:             f.entitySources,
		EntityIds:                 f.entityIDs,
		RecordedAtAfter:           f.recordedAfter,
		RecordedAtBefore:          f.recordedBefore,
		IncludeDeleted:            f.includeDeleted,
		AnnotationKeys:            f.annotationKeys,
		ReadingsMetricCodes:       f.metricCodes,
		ReadingsCategoricalLabels: f.catLabels,
		ReadingsTextNoteContains:  f.textContains,
	}
	if len(f.annotationKVRaw) > 0 {
		pf.AnnotationKv = make(map[string]string, len(f.annotationKVRaw))
		for _, pair := range f.annotationKVRaw {
			if k, v, ok := strings.Cut(pair, "="); ok {
				pf.AnnotationKv[k] = v
			}
		}
	}
	if cmd.Flags().Changed("readings-numeric-value-min") {
		v := f.numericMin
		pf.ReadingsNumericValueMin = &v
	}
	if cmd.Flags().Changed("readings-numeric-value-max") {
		v := f.numericMax
		pf.ReadingsNumericValueMax = &v
	}
	return pf
}

func dialClient(addr string) (*grpc.ClientConn, telemetryv1.TelemetryServiceClient, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, err
	}
	return conn, telemetryv1.NewTelemetryServiceClient(conn), nil
}

func newSearchCmd() *cobra.Command {
	var addr, backendStr, viewStr string
	var limit int32
	var flt filterFlags
	cmd := &cobra.Command{
		Use:   "search",
		Short: "Call SearchEvents RPC against the running gRPC server",
		Example: "  telemetry-grpc search --backend qpp --view full --entity-source RACK --entity-id S-0042\n" +
			"  telemetry-grpc search --backend sqlite --annotations-key tier --annotations env=prod --limit 3",
		RunE: func(cmd *cobra.Command, _ []string) error {
			conn, client, err := dialClient(addr)
			if err != nil {
				return err
			}
			defer conn.Close()

			backend := telemetryv1.Backend_BACKEND_QPP
			if strings.EqualFold(backendStr, "sqlite") {
				backend = telemetryv1.Backend_BACKEND_SQLITE
			}
			view := telemetryv1.ResponseView_RESPONSE_VIEW_IDS_ONLY
			if strings.EqualFold(viewStr, "full") {
				view = telemetryv1.ResponseView_RESPONSE_VIEW_FULL
			}

			resp, err := client.SearchEvents(cmd.Context(), &telemetryv1.SearchEventsRequest{
				Filter:  flt.toProto(cmd),
				Backend: backend,
				View:    view,
				Limit:   limit,
			})
			if err != nil {
				return err
			}
			fmt.Printf("backend=%s matched=%d returned=%d search=%.1f us hydrate=%.1f us\n",
				resp.GetBackend().String(), resp.GetTotalMatched(), len(resp.GetEventIds()),
				resp.GetSearchMicros(), resp.GetHydrateMicros())
			for i, id := range resp.GetEventIds() {
				if i < len(resp.GetEventsJson()) {
					fmt.Printf("  %s (hydrated %d B)\n", id, len(resp.GetEventsJson()[i]))
				} else {
					fmt.Printf("  %s\n", id)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:50051", "gRPC server address")
	cmd.Flags().StringVar(&backendStr, "backend", "qpp", "Query backend: qpp or sqlite")
	cmd.Flags().StringVar(&viewStr, "view", "ids", "Response view: ids or full (hydrates 41-field JSON via PK DB)")
	cmd.Flags().Int32Var(&limit, "limit", 10, "Max event IDs to return")
	bindFilterFlags(cmd, &flt)
	return cmd
}

func newGetCmd() *cobra.Command {
	var addr, eventID string
	cmd := &cobra.Command{
		Use:     "get",
		Short:   "Call GetEvent RPC to hydrate one full 41-field record by primary key",
		Example: "  telemetry-grpc get --event-id e51eaf99-dded-4581-8ed0-24869a7a3c8d",
		RunE: func(cmd *cobra.Command, _ []string) error {
			conn, client, err := dialClient(addr)
			if err != nil {
				return err
			}
			defer conn.Close()

			resp, err := client.GetEvent(cmd.Context(), &telemetryv1.GetEventRequest{EventId: eventID})
			if err != nil {
				return err
			}
			fmt.Printf("event_id=%s bytes=%d\n%s\n", resp.GetEventId(), len(resp.GetEventJson()), string(resp.GetEventJson()))
			return nil
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:50051", "gRPC server address")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Primary key UUID (required)")
	_ = cmd.MarkFlagRequired("event-id")
	return cmd
}

func newCompareCmd() *cobra.Command {
	var addr string
	var limit int32
	var flt filterFlags
	cmd := &cobra.Command{
		Use:     "compare",
		Short:   "Call CompareBackends RPC to verify QPP vs SQLite parity and latency side-by-side",
		Example: "  telemetry-grpc compare --entity-source RACK --annotations env=prod --readings-text-note-contains spike",
		RunE: func(cmd *cobra.Command, _ []string) error {
			conn, client, err := dialClient(addr)
			if err != nil {
				return err
			}
			defer conn.Close()

			resp, err := client.CompareBackends(cmd.Context(), &telemetryv1.CompareBackendsRequest{
				Filter: flt.toProto(cmd),
				Limit:  limit,
			})
			if err != nil {
				return err
			}
			filterRatio := 0.0
			if resp.GetQpp().GetSearchMicros() > 0 {
				filterRatio = resp.GetSqlite().GetSearchMicros() / resp.GetQpp().GetSearchMicros()
			}
			fmt.Printf("parity_exact=%t filter_ratio=%.1fx (key resolution only; excludes PK hydration)\n", resp.GetParityExact(), filterRatio)
			fmt.Printf("  QPP:    matched=%d latency=%.1f us sample=%v\n",
				resp.GetQpp().GetTotalMatched(), resp.GetQpp().GetSearchMicros(), resp.GetQpp().GetSampleEventIds())
			fmt.Printf("  SQLite: matched=%d latency=%.1f us sample=%v\n",
				resp.GetSqlite().GetTotalMatched(), resp.GetSqlite().GetSearchMicros(), resp.GetSqlite().GetSampleEventIds())
			return nil
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:50051", "gRPC server address")
	cmd.Flags().Int32Var(&limit, "limit", 3, "Sample UUIDs to display")
	bindFilterFlags(cmd, &flt)
	return cmd
}
