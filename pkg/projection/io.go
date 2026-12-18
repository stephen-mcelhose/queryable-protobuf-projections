package projection

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// ReadRecords reads JSON records from r, automatically supporting:
//  1. Bare JSON array: [{"id": ...}, ...]
//  2. Wrapper JSON object: {"<jsonKey>": [{"id": ...}, ...]}
//  3. NDJSON / JSONL stream (one JSON object per line)
func ReadRecords(r io.Reader, jsonKey string) ([]map[string]any, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read records: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var arr []map[string]any
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, fmt.Errorf("unmarshal JSON array: %w", err)
		}
		return arr, nil
	}
	if trimmed[0] == '{' {
		if recs, ok, err := tryUnmarshalWrapper(trimmed, jsonKey); err != nil {
			return nil, err
		} else if ok {
			return recs, nil
		}
		return parseJSONL(trimmed)
	}
	return nil, fmt.Errorf("unsupported JSON input starting with %q (expected JSON array, wrapper object, or JSONL)", string(trimmed[:1]))
}

// DecodeReader reads a complete QPP binary projection from r and decodes it.
func DecodeReader(r io.Reader, reg *BijectiveRegistry) (*Dataset, error) {
	blob, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read qpp stream: %w", err)
	}
	return Decode(blob, reg)
}

func tryUnmarshalWrapper(raw []byte, jsonKey string) ([]map[string]any, bool, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		// Multiple JSON objects (JSONL) fail single-object unmarshal; let parseJSONL handle it.
		return nil, false, nil
	}
	if jsonKey == "" {
		return nil, false, nil
	}
	arrRaw, ok := top[jsonKey]
	if !ok {
		return nil, false, nil
	}
	if trimmedArr := bytes.TrimSpace(arrRaw); len(trimmedArr) == 0 || trimmedArr[0] != '[' {
		return nil, false, nil
	}
	var records []map[string]any
	if err := json.Unmarshal(arrRaw, &records); err != nil {
		return nil, false, fmt.Errorf("unmarshal JSON key %q array: %w", jsonKey, err)
	}
	return records, true, nil
}

func parseJSONL(raw []byte) ([]map[string]any, error) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	// Allow up to 16 MB per line for wide archival JSON records.
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var records []map[string]any
	lineNum := 0
	for sc.Scan() {
		lineNum++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("parse JSONL line %d: %w", lineNum, err)
		}
		records = append(records, rec)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan JSONL: %w", err)
	}
	return records, nil
}
