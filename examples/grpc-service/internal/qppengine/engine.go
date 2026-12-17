package qppengine

import (
	"context"
	"errors"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/domain"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/telemetry/generated/telemetryqpp"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// Engine adapts an in-memory QPP Dataset to domain.SearchEngine.
type Engine struct {
	ds *projection.Dataset
}

// New validates the Dataset and returns a QPP SearchEngine.
func New(ds *projection.Dataset) (*Engine, error) {
	if ds == nil {
		return nil, errors.New("qpp dataset is required")
	}
	return &Engine{ds: ds}, nil
}

// Load decodes a .bin projection from disk and constructs an Engine.
func Load(binPath string) (*Engine, error) {
	ds, err := telemetryqpp.Load(binPath)
	if err != nil {
		return nil, err
	}
	return New(ds)
}

// Name identifies this backend.
func (e *Engine) Name() domain.Backend { return domain.BackendQPP }

// Search evaluates flt against the in-memory QPP projection.
func (e *Engine) Search(_ context.Context, flt domain.Filter) (domain.SearchResult, error) {
	res, err := telemetryqpp.Search(e.ds, toQPPFilter(flt))
	if err != nil {
		return domain.SearchResult{}, err
	}
	return domain.SearchResult{
		Backend:       domain.BackendQPP,
		IDs:           res.IDs,
		ElapsedMicros: res.ElapsedMicros,
	}, nil
}

func toQPPFilter(f domain.Filter) telemetryqpp.Filter {
	return telemetryqpp.Filter{
		EventID:                  f.EventIDs,
		BatchGroup:               f.BatchGroups,
		GroupInstance:            f.GroupInstances,
		EntitySource:             f.EntitySources,
		EntityID:                 f.EntityIDs,
		RecordedAtAfter:          f.RecordedAtAfter,
		RecordedAtBefore:         f.RecordedAtBefore,
		IncludeDeleted:           f.IncludeDeleted,
		AnnotationsKeys:          f.AnnotationKeys,
		AnnotationsKV:            f.AnnotationKV,
		ReadingsMetricCode:       f.ReadingsMetricCodes,
		ReadingsNumericValueMin:  f.ReadingsNumericValueMin,
		ReadingsNumericValueMax:  f.ReadingsNumericValueMax,
		ReadingsCategoricalLabel: f.ReadingsCategoricalLabels,
		ReadingsTextNoteContains: f.ReadingsTextNoteContains,
	}
}
