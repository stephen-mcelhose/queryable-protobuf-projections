package domain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// ErrNotFound indicates a primary-key lookup found no record.
var ErrNotFound = errors.New("event not found")

// ErrInvalidFilter indicates a caller-supplied filter parameter failed validation.
var ErrInvalidFilter = errors.New("invalid filter")

// Service orchestrates dual-mode search, PK hydration, and backend parity comparison.
type Service struct {
	qpp      SearchEngine
	sqlite   SearchEngine
	hydrator EventHydrator
}

// NewService validates required ports at construction.
func NewService(qpp, sqlite SearchEngine, hydrator EventHydrator) (*Service, error) {
	if qpp == nil {
		return nil, errors.New("qpp search engine is required")
	}
	if sqlite == nil {
		return nil, errors.New("sqlite search engine is required")
	}
	if hydrator == nil {
		return nil, errors.New("event hydrator is required")
	}
	return &Service{qpp: qpp, sqlite: sqlite, hydrator: hydrator}, nil
}

// Search evaluates flt on the chosen backend and optionally hydrates full records by PK.
func (s *Service) Search(ctx context.Context, backend Backend, flt Filter, limit int, hydrate bool) (HydratedResult, error) {
	if err := validateFilter(flt); err != nil {
		return HydratedResult{}, err
	}
	engine, err := s.selectEngine(backend)
	if err != nil {
		return HydratedResult{}, err
	}
	sr, err := engine.Search(ctx, flt)
	if err != nil {
		return HydratedResult{}, err
	}
	pageIDs := applyLimit(sr.IDs, limit)
	out := HydratedResult{
		Backend:      sr.Backend,
		TotalMatched: len(sr.IDs),
		IDs:          pageIDs,
		SearchMicros: sr.ElapsedMicros,
	}
	if hydrate && len(pageIDs) > 0 {
		t0 := time.Now()
		payloads, err := s.hydrator.BatchGetByIDs(ctx, pageIDs)
		if err != nil {
			return HydratedResult{}, err
		}
		out.Payloads = payloads
		out.HydrateMicros = float64(time.Since(t0).Nanoseconds()) / 1000.0
	}
	return out, nil
}

// GetEvent fetches a single lossless TelemetryEvent payload by primary key.
func (s *Service) GetEvent(ctx context.Context, eventID string) ([]byte, error) {
	payload, ok, err := s.hydrator.GetByID(ctx, eventID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, eventID)
	}
	return payload, nil
}

// Compare runs flt against both QPP and SQLite and checks exact ordered UUID parity.
func (s *Service) Compare(ctx context.Context, flt Filter) (ComparisonResult, error) {
	if err := validateFilter(flt); err != nil {
		return ComparisonResult{}, err
	}
	qppRes, err := s.qpp.Search(ctx, flt)
	if err != nil {
		return ComparisonResult{}, err
	}
	sqlRes, err := s.sqlite.Search(ctx, flt)
	if err != nil {
		return ComparisonResult{}, err
	}
	return ComparisonResult{
		QPP:         qppRes,
		SQLite:      sqlRes,
		ParityExact: slices.Equal(qppRes.IDs, sqlRes.IDs),
	}, nil
}

func (s *Service) selectEngine(backend Backend) (SearchEngine, error) {
	switch backend {
	case "", BackendQPP:
		return s.qpp, nil
	case BackendSQLite:
		return s.sqlite, nil
	default:
		return nil, fmt.Errorf("unknown backend %q", backend)
	}
}

func applyLimit(ids []string, limit int) []string {
	if limit <= 0 || limit >= len(ids) {
		return ids
	}
	return ids[:limit]
}

func validateFilter(flt Filter) error {
	for _, ts := range []string{flt.RecordedAtAfter, flt.RecordedAtBefore} {
		if ts == "" {
			continue
		}
		if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
			return fmt.Errorf("%w: invalid RFC3339 timestamp %q: %v", ErrInvalidFilter, ts, err)
		}
	}
	return nil
}
