package grpcserver

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	telemetryv1 "github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/gen/telemetryv1"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/domain"
)

// Server adapts domain.Service to the gRPC TelemetryServiceServer interface.
type Server struct {
	telemetryv1.UnimplementedTelemetryServiceServer
	svc *domain.Service
}

// New validates svc and constructs a gRPC Server.
func New(svc *domain.Service) (*Server, error) {
	if svc == nil {
		return nil, errors.New("domain service is required")
	}
	return &Server{svc: svc}, nil
}

// SearchEvents executes a typed filter on the requested backend with optional PK hydration.
func (s *Server) SearchEvents(ctx context.Context, req *telemetryv1.SearchEventsRequest) (*telemetryv1.SearchEventsResponse, error) {
	backend, err := protoToBackend(req.GetBackend())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	hydrate := req.GetView() == telemetryv1.ResponseView_RESPONSE_VIEW_FULL
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 10
	}

	res, err := s.svc.Search(ctx, backend, protoToFilter(req.GetFilter()), limit, hydrate)
	if errors.Is(err, domain.ErrInvalidFilter) {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "search failed: %v", err)
	}
	return &telemetryv1.SearchEventsResponse{
		Backend:       backendToProto(res.Backend),
		TotalMatched:  int32(res.TotalMatched),
		EventIds:      res.IDs,
		EventsJson:    res.Payloads,
		SearchMicros:  res.SearchMicros,
		HydrateMicros: res.HydrateMicros,
	}, nil
}

// GetEvent fetches a single full 41-field TelemetryEvent JSON payload by primary key.
func (s *Server) GetEvent(ctx context.Context, req *telemetryv1.GetEventRequest) (*telemetryv1.GetEventResponse, error) {
	if req.GetEventId() == "" {
		return nil, status.Error(codes.InvalidArgument, "event_id is required")
	}
	payload, err := s.svc.GetEvent(ctx, req.GetEventId())
	if errors.Is(err, domain.ErrNotFound) {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get event failed: %v", err)
	}
	return &telemetryv1.GetEventResponse{
		EventId:   req.GetEventId(),
		EventJson: payload,
	}, nil
}

// CompareBackends runs the same typed filter on QPP and SQLite and returns parity & latencies.
func (s *Server) CompareBackends(ctx context.Context, req *telemetryv1.CompareBackendsRequest) (*telemetryv1.CompareBackendsResponse, error) {
	cmp, err := s.svc.Compare(ctx, protoToFilter(req.GetFilter()))
	if errors.Is(err, domain.ErrInvalidFilter) {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "compare failed: %v", err)
	}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 3
	}
	return &telemetryv1.CompareBackendsResponse{
		Qpp: &telemetryv1.BackendSummary{
			Backend:        telemetryv1.Backend_BACKEND_QPP,
			TotalMatched:   int32(len(cmp.QPP.IDs)),
			SearchMicros:   cmp.QPP.ElapsedMicros,
			SampleEventIds: sampleIDs(cmp.QPP.IDs, limit),
		},
		Sqlite: &telemetryv1.BackendSummary{
			Backend:        telemetryv1.Backend_BACKEND_SQLITE,
			TotalMatched:   int32(len(cmp.SQLite.IDs)),
			SearchMicros:   cmp.SQLite.ElapsedMicros,
			SampleEventIds: sampleIDs(cmp.SQLite.IDs, limit),
		},
		ParityExact: cmp.ParityExact,
	}, nil
}

func protoToBackend(b telemetryv1.Backend) (domain.Backend, error) {
	switch b {
	case telemetryv1.Backend_BACKEND_UNSPECIFIED, telemetryv1.Backend_BACKEND_QPP:
		return domain.BackendQPP, nil
	case telemetryv1.Backend_BACKEND_SQLITE:
		return domain.BackendSQLite, nil
	default:
		return "", errors.New("unsupported backend")
	}
}

func backendToProto(b domain.Backend) telemetryv1.Backend {
	if b == domain.BackendSQLite {
		return telemetryv1.Backend_BACKEND_SQLITE
	}
	return telemetryv1.Backend_BACKEND_QPP
}

func protoToFilter(f *telemetryv1.EventFilter) domain.Filter {
	if f == nil {
		return domain.Filter{}
	}
	out := domain.Filter{
		EventIDs:                  f.GetEventIds(),
		BatchGroups:               f.GetBatchGroups(),
		GroupInstances:            f.GetGroupInstances(),
		EntitySources:             f.GetEntitySources(),
		EntityIDs:                 f.GetEntityIds(),
		RecordedAtAfter:           f.GetRecordedAtAfter(),
		RecordedAtBefore:          f.GetRecordedAtBefore(),
		IncludeDeleted:            f.GetIncludeDeleted(),
		AnnotationKeys:            f.GetAnnotationKeys(),
		AnnotationKV:              f.GetAnnotationKv(),
		ReadingsMetricCodes:       f.GetReadingsMetricCodes(),
		ReadingsCategoricalLabels: f.GetReadingsCategoricalLabels(),
		ReadingsTextNoteContains:  f.GetReadingsTextNoteContains(),
	}
	if f.ReadingsNumericValueMin != nil {
		v := f.GetReadingsNumericValueMin()
		out.ReadingsNumericValueMin = &v
	}
	if f.ReadingsNumericValueMax != nil {
		v := f.GetReadingsNumericValueMax()
		out.ReadingsNumericValueMax = &v
	}
	return out
}

func sampleIDs(ids []string, limit int) []string {
	if len(ids) <= limit {
		return ids
	}
	return ids[:limit]
}
