package projection

import "errors"

var (
	// ErrNilDataset is returned when an operation or query receives a nil *Dataset.
	ErrNilDataset = errors.New("dataset must not be nil")

	// ErrFieldUnresolved is returned when a query references an unknown or IGNORED field.
	ErrFieldUnresolved = errors.New("field is not present in projection profile (ignored or unknown)")

	// ErrTableUnresolved is returned when a query references an unknown or IGNORED child table.
	ErrTableUnresolved = errors.New("child table is not present in projection profile (ignored or unknown)")

	// ErrIncompatibleStrategy is returned when a column strategy does not support the requested query operator or mode.
	ErrIncompatibleStrategy = errors.New("incompatible encoding strategy for operation")

	// ErrCorruptWireBlob is returned when binary framing, magic bytes, or metadata in a .bin projection are malformed or truncated.
	ErrCorruptWireBlob = errors.New("corrupt or truncated QPP binary projection")

	// ErrFailClosedViolation is returned by CompilePlan when a manifest fails ADR-0003 fail-closed validation.
	ErrFailClosedViolation = errors.New("fail-closed manifest validation violation")

	// ErrMalformedValue is returned when an input scalar (e.g. UUID, timestamp) cannot be parsed or encoded.
	ErrMalformedValue = errors.New("malformed column input value")

	// ErrCodecNotFound is returned when a requested bijective codec is missing from the registry.
	ErrCodecNotFound = errors.New("bijective codec not registered")
)
