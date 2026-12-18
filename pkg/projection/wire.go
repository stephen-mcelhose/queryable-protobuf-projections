package projection

import (
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// headerFixedSize is the fixed binary header byte length:
// 8B MagicQPP + 4B rowCount (u32 LE) + 1B rowIDBytes (u8) + 4B metaLength (u32 LE) = 17B.
const headerFixedSize = 17

type wireMeta struct {
	Profile     string          `json:"profile"`
	Root        string          `json:"root"`
	RootCols    []wireColMeta   `json:"root_cols"`
	ChildTables []wireTableMeta `json:"child_tables"`
}

type wireColMeta struct {
	Path     string         `json:"path"`
	Strategy string         `json:"strategy"`
	Options  map[string]any `json:"options"`
}

type wireTableMeta struct {
	Name         string        `json:"name"`
	RepeatedRoot string        `json:"repeated_root"`
	OneofBranch  string        `json:"oneof_branch,omitempty"`
	RowCount     int           `json:"row_count"`
	Cols         []wireColMeta `json:"cols"`
}

func numericPrecision(opts map[string]any) string {
	if prec, _ := opts["precision"].(string); prec != "" {
		return prec
	}
	return "f32"
}

// ParseISO8601Micros parses an RFC3339/ISO-8601 timestamp to Unix microseconds (-1 when empty).
func ParseISO8601Micros(ts string) (int64, error) {
	if ts == "" {
		return -1, nil
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0, err
	}
	return t.UnixMicro(), nil
}

// ParseUUID parses a canonical hyphenated UUID string into 16 raw bytes.
func ParseUUID(s string) ([16]byte, error) {
	return parseUUID(s)
}

// FormatUUID formats 16 raw UUID bytes into a canonical lowercase hyphenated string.
func FormatUUID(u [16]byte) string {
	return formatUUID(u)
}

func parseUUID(s string) ([16]byte, error) {
	var out [16]byte
	clean := strings.ReplaceAll(s, "-", "")
	if len(clean) != 32 {
		return out, fmt.Errorf("expected 32 hex chars, got %d", len(clean))
	}
	if _, err := hex.Decode(out[:], []byte(clean)); err != nil {
		return out, err
	}
	return out, nil
}

func formatUUID(u [16]byte) string {
	var dst [36]byte
	hex.Encode(dst[0:8], u[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], u[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], u[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], u[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], u[10:16])
	return string(dst[:])
}
