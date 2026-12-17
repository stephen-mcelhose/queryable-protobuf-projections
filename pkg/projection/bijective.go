package projection

// BijectiveCodec defines the pluggable 1:1 bit-packing port (ADR-0001 / Exp 04 plugins).
// Concrete grammar codecs live outside internal/projection (e.g., internal/codecs) and are
// registered at the composition root.
type BijectiveCodec interface {
	Name() string
	EncodeColumn(values []any, records []map[string]any, opts map[string]any) ([]byte, error)
	DecodeColumn(buf []byte, offset int, n int) (ColumnValue, int, error)
}

// BijectiveRegistry stores named bijective codecs for fail-closed lookup.
type BijectiveRegistry struct {
	codecs map[string]BijectiveCodec
}

// NewRegistry constructs an empty bijective codec registry.
func NewRegistry() *BijectiveRegistry {
	return &BijectiveRegistry{codecs: make(map[string]BijectiveCodec)}
}

// Register adds or replaces a codec in the registry.
func (r *BijectiveRegistry) Register(c BijectiveCodec) {
	if r == nil || c == nil {
		return
	}
	r.codecs[c.Name()] = c
}

// Lookup returns a registered bijective codec by name.
func (r *BijectiveRegistry) Lookup(name string) (BijectiveCodec, bool) {
	if r == nil {
		return nil, false
	}
	c, ok := r.codecs[name]
	return c, ok
}
