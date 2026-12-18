package projection

import "errors"

// MagicQPP is the canonical 8-byte self-describing header for Queryable Protobuf Projections v1.
var MagicQPP = [8]byte{'Q', 'P', 'P', 0x00, 0x00, 0x00, 0x00, 0x01}

// ErrUnimplemented is returned by stubbed functions prior to bottom-up TDD.
var ErrUnimplemented = errors.New("unimplemented")

// EncodingStrategy mirrors ADR-0003's fail-closed per-field encoding taxonomy.
type EncodingStrategy string

const (
	StrategyUnspecified  EncodingStrategy = "ENCODING_UNSPECIFIED"
	StrategyNumeric      EncodingStrategy = "NUMERIC"
	StrategyEnum         EncodingStrategy = "ENUM"
	StrategyDict         EncodingStrategy = "DICT"
	StrategyDictionary   EncodingStrategy = "DICTIONARY"
	StrategyBounded      EncodingStrategy = "BOUNDED" // Backward-compatible alias for DICT
	StrategyBijective    EncodingStrategy = "BIJECTIVE"
	StrategyTimestamp    EncodingStrategy = "TIMESTAMP"
	StrategyUUID         EncodingStrategy = "UUID"
	StrategyShreddedMap  EncodingStrategy = "SHREDDED_MAP"
	StrategyTextResidual EncodingStrategy = "TEXT_RESIDUAL"
	StrategyDerived      EncodingStrategy = "DERIVED"
	StrategyIgnored      EncodingStrategy = "IGNORED"
)

// IsValid reports whether s is a recognized ADR-0003 strategy other than UNSPECIFIED.
func (s EncodingStrategy) IsValid() bool {
	switch s {
	case StrategyNumeric,
		StrategyEnum,
		StrategyDict,
		StrategyDictionary,
		StrategyBounded,
		StrategyBijective,
		StrategyTimestamp,
		StrategyUUID,
		StrategyShreddedMap,
		StrategyTextResidual,
		StrategyDerived,
		StrategyIgnored:
		return true
	default:
		return false
	}
}

// Canonical returns the canonical normalized strategy identifier (e.g. DICTIONARY/BOUNDED -> DICT).
func (s EncodingStrategy) Canonical() EncodingStrategy {
	switch s {
	case StrategyDictionary, StrategyBounded:
		return StrategyDict
	default:
		return s
	}
}

// FieldTag declares the explicit ADR-0003 strategy and codec options for one proto path.
type FieldTag struct {
	Strategy            EncodingStrategy `json:"strategy"`
	Codec               string           `json:"codec,omitempty"`
	Precision           string           `json:"precision,omitempty"`
	Mode                string           `json:"mode,omitempty"`
	DerivedFrom         string           `json:"derived_from,omitempty"`
	ValidateDerivedJSON string           `json:"validate_derived_json,omitempty"`
	FallbackJSON        string           `json:"fallback_json,omitempty"`
	Required            bool             `json:"required,omitempty"`
}

// Manifest is the sidecar JSON encoding contract loaded at build/encode time.
type Manifest struct {
	Profile     string              `json:"profile"`
	RootMessage string              `json:"root_message"`
	Description string              `json:"description,omitempty"`
	Fields      map[string]FieldTag `json:"fields"`
}

// SchemaField is a pure, protobuf-free description of one field in a schema tree.
// Infrastructure adapters (e.g. protoadapter) translate FileDescriptorSet into SchemaTree.
type SchemaField struct {
	Name        string
	JSONName    string
	IsMessage   bool
	IsMap       bool
	IsWellKnown bool
	IsRepeated  bool
	IsRecursive bool
	Children    []SchemaField
}

// SchemaTree is the pure domain representation of a root protobuf message.
type SchemaTree struct {
	RootShortName string
	Fields        []SchemaField
}

// ColumnSpec describes one active encoded column in a CompiledPlan.
type ColumnSpec struct {
	ProtoPath       string
	JSONPath        []string
	Strategy        EncodingStrategy
	Options         map[string]any
	RepeatedRoot    string
	RepeatedJSONKey string
	SubtableBranch  string
	SubtableJSONKey string
	IsMap           bool
}

// CompiledPlan is the validated, fail-closed encoding plan produced by CompilePlan.
type CompiledPlan struct {
	Profile            string
	RootShortName      string
	Columns            []ColumnSpec
	DerivedPaths       []string
	IgnoredPaths       []string
	VisitedProtoFields int
}

// DictColumn holds a dictionary-coded column (0 = absent/null; 1..V = vocab index).
type DictColumn struct {
	Width uint8 // 1=u8, 2=u16, 4=u32
	IDs   []uint32
	Vocab map[string]uint32
	Rev   []string // 1-indexed via Rev[id-1]
}

// ShreddedKeyKind identifies the adaptive storage tier for one shredded map key.
type ShreddedKeyKind uint8

const (
	ShredConstFull ShreddedKeyKind = 1
	ShredConstMask ShreddedKeyKind = 2
	ShredDenseDict ShreddedKeyKind = 3
	ShredSparseCOO ShreddedKeyKind = 4
)

// ShreddedKey holds the decoded query index for a single map<string,string> key.
type ShreddedKey struct {
	Kind     ShreddedKeyKind
	ConstVal string
	Mask     []bool
	Rows     []uint32
	Dict     DictColumn
}

// ColumnValue is the typed decoded representation of one column.
type ColumnValue struct {
	Strategy    EncodingStrategy
	UUIDs       [][16]byte
	Uint32s     []uint32
	Float32s    []float32
	Float64s    []float64
	Int64s      []int64
	Bools       []bool
	Strings     []string
	Dict        *DictColumn
	ShreddedMap map[string]ShreddedKey
	UUIDIndex   map[[16]byte]int
}

// ChildTable holds a repeated sub-message table keyed by parent RowIDs.
type ChildTable struct {
	Name    string
	Count   int
	RowIDs  []uint32
	Columns map[string]ColumnValue
}

// Dataset is a fully decoded, self-describing QPP projection in memory.
type Dataset struct {
	Profile  string
	Root     string
	RowCount int
	Columns  map[string]ColumnValue
	Tables   map[string]ChildTable
}

// EncodeResult bundles the encoded binary blob and per-component byte counts.
type EncodeResult struct {
	Blob           []byte
	ComponentBytes map[string]int
}
