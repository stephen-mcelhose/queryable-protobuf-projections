package domain

import "context"

// Backend identifies which query engine evaluates a Filter.
type Backend string

const (
	BackendQPP    Backend = "qpp"
	BackendSQLite Backend = "sqlite"
)

// Filter captures the 12 typed access patterns shared by QPP and SQLite.
type Filter struct {
	EventIDs                  []string
	BatchGroups               []string
	GroupInstances            []string
	EntitySources             []string
	EntityIDs                 []string
	RecordedAtAfter           string
	RecordedAtBefore          string
	IncludeDeleted            bool
	AnnotationKeys            []string
	AnnotationKV              map[string]string
	ReadingsMetricCodes       []string
	ReadingsNumericValueMin   *float64
	ReadingsNumericValueMax   *float64
	ReadingsCategoricalLabels []string
	ReadingsTextNoteContains  string
}

// SearchResult holds ordered matching event UUIDs and engine latency.
type SearchResult struct {
	Backend       Backend
	IDs           []string
	ElapsedMicros float64
}

// HydratedResult combines search output with optional full-record payloads.
type HydratedResult struct {
	Backend       Backend
	TotalMatched  int
	IDs           []string
	Payloads      [][]byte
	SearchMicros  float64
	HydrateMicros float64
}

// ComparisonResult captures side-by-side execution on QPP and SQLite.
type ComparisonResult struct {
	QPP         SearchResult
	SQLite      SearchResult
	ParityExact bool
}

// SearchEngine evaluates a typed Filter and returns ordered matching event UUIDs.
type SearchEngine interface {
	Name() Backend
	Search(ctx context.Context, flt Filter) (SearchResult, error)
}

// EventHydrator fetches full lossless 41-field TelemetryEvent records by primary key.
type EventHydrator interface {
	GetByID(ctx context.Context, eventID string) ([]byte, bool, error)
	BatchGetByIDs(ctx context.Context, eventIDs []string) ([][]byte, error)
}
