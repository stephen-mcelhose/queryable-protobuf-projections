package projection

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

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

// Encode serializes JSON-decoded records into a self-describing QPP binary blob.
func Encode(plan CompiledPlan, records []map[string]any, reg *BijectiveRegistry) (EncodeResult, error) {
	if reg == nil {
		reg = NewRegistry()
	}
	n := len(records)
	rowIDBytes := uint8(2)
	if n >= 65536 {
		rowIDBytes = 4
	}

	var rootCols []ColumnSpec
	repShared := map[string][]ColumnSpec{}
	repBranches := map[string]map[string][]ColumnSpec{}
	repBranchOrder := map[string][]string{}
	repJSONKey := map[string]string{}
	branchJSONKey := map[string]string{}

	for _, col := range plan.Columns {
		if col.RepeatedRoot == "" {
			rootCols = append(rootCols, col)
			continue
		}
		repJSONKey[col.RepeatedRoot] = col.RepeatedJSONKey
		if col.SubtableBranch == "" {
			repShared[col.RepeatedRoot] = append(repShared[col.RepeatedRoot], col)
		} else {
			if repBranches[col.RepeatedRoot] == nil {
				repBranches[col.RepeatedRoot] = map[string][]ColumnSpec{}
			}
			if _, exists := repBranches[col.RepeatedRoot][col.SubtableBranch]; !exists {
				repBranchOrder[col.RepeatedRoot] = append(repBranchOrder[col.RepeatedRoot], col.SubtableBranch)
			}
			repBranches[col.RepeatedRoot][col.SubtableBranch] = append(repBranches[col.RepeatedRoot][col.SubtableBranch], col)
			branchJSONKey[col.RepeatedRoot+":"+col.SubtableBranch] = col.SubtableJSONKey
		}
	}

	var payload bytes.Buffer
	compBytes := map[string]int{}
	rootMeta := make([]wireColMeta, 0, len(rootCols))

	for _, col := range rootCols {
		fb, _ := col.Options["fallback_json"].(string)
		vals := make([]any, n)
		for i, rec := range records {
			vals[i] = extractNested(rec, col.JSONPath, fb)
		}
		raw, err := encodeColumnValues(col, vals, records, rowIDBytes, reg)
		if err != nil {
			return EncodeResult{}, fmt.Errorf("encode root column %q: %w", col.ProtoPath, err)
		}
		payload.Write(raw)
		compBytes[col.ProtoPath] = len(raw)
		rootMeta = append(rootMeta, wireColMeta{
			Path:     col.ProtoPath,
			Strategy: string(col.Strategy),
			Options:  col.Options,
		})
	}

	repRoots := make([]string, 0, len(repJSONKey))
	for r := range repJSONKey {
		repRoots = append(repRoots, r)
	}
	sort.Strings(repRoots)

	var childMeta []wireTableMeta
	for _, repRoot := range repRoots {
		rjson := repJSONKey[repRoot]
		branches := repBranchOrder[repRoot]
		if len(branches) == 0 {
			branches = []string{""}
		}
		for _, bname := range branches {
			tableName := repRoot
			var cols []ColumnSpec
			var bjson string
			if bname != "" {
				tableName = repRoot + ":" + bname
				bjson = branchJSONKey[tableName]
				cols = append(append([]ColumnSpec(nil), repShared[repRoot]...), repBranches[repRoot][bname]...)
			} else {
				cols = repShared[repRoot]
			}

			isTextTable := false
			for _, c := range cols {
				if c.Strategy == StrategyTextResidual {
					isTextTable = true
					break
				}
			}

			var rowIDs []uint32
			colVals := make([][]any, len(cols))

			for rIdx, rec := range records {
				rawItems, ok := rec[rjson].([]any)
				if !ok || len(rawItems) == 0 {
					continue
				}
				for _, item := range rawItems {
					elem, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if bjson != "" {
						if _, has := elem[bjson]; !has {
							continue
						}
					}
					extracted := make([]any, len(cols))
					for i, c := range cols {
						fb, _ := c.Options["fallback_json"].(string)
						extracted[i] = extractNested(elem, c.JSONPath[1:], fb)
					}
					if shouldSkipChildRow(cols, extracted, bname, isTextTable) {
						continue
					}
					rowIDs = append(rowIDs, uint32(rIdx))
					for i, v := range extracted {
						colVals[i] = append(colVals[i], v)
					}
				}
			}

			startLen := payload.Len()
			writeRowIDs(&payload, rowIDs, rowIDBytes)
			tCols := make([]wireColMeta, 0, len(cols))
			for i, c := range cols {
				raw, err := encodeColumnValues(c, colVals[i], records, rowIDBytes, reg)
				if err != nil {
					return EncodeResult{}, fmt.Errorf("encode child %s.%s: %w", tableName, c.ProtoPath, err)
				}
				payload.Write(raw)
				tCols = append(tCols, wireColMeta{
					Path:     c.ProtoPath,
					Strategy: string(c.Strategy),
					Options:  c.Options,
				})
			}
			compBytes[tableName] = payload.Len() - startLen
			childMeta = append(childMeta, wireTableMeta{
				Name:         tableName,
				RepeatedRoot: repRoot,
				OneofBranch:  bname,
				RowCount:     len(rowIDs),
				Cols:         tCols,
			})
		}
	}

	metaBytes, err := json.Marshal(wireMeta{
		Profile:     plan.Profile,
		Root:        plan.RootShortName,
		RootCols:    rootMeta,
		ChildTables: childMeta,
	})
	if err != nil {
		return EncodeResult{}, fmt.Errorf("marshal wire metadata: %w", err)
	}

	var out bytes.Buffer
	out.Grow(17 + len(metaBytes) + payload.Len())
	out.Write(MagicQPP[:])
	_ = binary.Write(&out, binary.LittleEndian, uint32(n))
	out.WriteByte(rowIDBytes)
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(metaBytes)))
	out.Write(metaBytes)
	compBytes["_header_and_meta"] = out.Len()
	out.Write(payload.Bytes())

	return EncodeResult{Blob: out.Bytes(), ComponentBytes: compBytes}, nil
}

// Decode reads a self-describing QPP binary blob strictly from bytes.
func Decode(blob []byte, reg *BijectiveRegistry) (*Dataset, error) {
	if reg == nil {
		reg = NewRegistry()
	}
	if len(blob) < 17 {
		return nil, fmt.Errorf("blob too short: %d bytes", len(blob))
	}
	if !bytes.Equal(blob[:8], MagicQPP[:]) {
		return nil, fmt.Errorf("bad magic: %q (expected %q)", blob[:8], MagicQPP[:])
	}
	n := int(binary.LittleEndian.Uint32(blob[8:12]))
	rowIDBytes := blob[12]
	metaLen := int(binary.LittleEndian.Uint32(blob[13:17]))
	offset := 17
	if offset+metaLen > len(blob) {
		return nil, fmt.Errorf("metadata truncated: need %d bytes, have %d", metaLen, len(blob)-offset)
	}
	var meta wireMeta
	if err := json.Unmarshal(blob[offset:offset+metaLen], &meta); err != nil {
		return nil, fmt.Errorf("unmarshal wire metadata: %w", err)
	}
	offset += metaLen

	cols := make(map[string]ColumnValue, len(meta.RootCols))
	for _, cm := range meta.RootCols {
		val, next, err := decodeColumn(blob, offset, n, rowIDBytes, cm, reg)
		if err != nil {
			return nil, fmt.Errorf("decode root column %q: %w", cm.Path, err)
		}
		cols[cm.Path] = val
		offset = next
	}

	tables := make(map[string]ChildTable, len(meta.ChildTables))
	for _, tm := range meta.ChildTables {
		rowIDs, next, err := readRowIDs(blob, offset, tm.RowCount, rowIDBytes)
		if err != nil {
			return nil, fmt.Errorf("decode table %q row_ids: %w", tm.Name, err)
		}
		offset = next
		tcols := make(map[string]ColumnValue, len(tm.Cols))
		for _, cm := range tm.Cols {
			val, nextOff, err := decodeColumn(blob, offset, tm.RowCount, rowIDBytes, cm, reg)
			if err != nil {
				return nil, fmt.Errorf("decode table %q col %q: %w", tm.Name, cm.Path, err)
			}
			tcols[cm.Path] = val
			offset = nextOff
		}
		tables[tm.Name] = ChildTable{
			Name:    tm.Name,
			Count:   tm.RowCount,
			RowIDs:  rowIDs,
			Columns: tcols,
		}
	}

	if offset != len(blob) {
		return nil, fmt.Errorf("trailing bytes after decode: consumed %d / %d", offset, len(blob))
	}

	for name, col := range cols {
		if col.Strategy == StrategyUUID && len(col.UUIDs) == n {
			idx := make(map[[16]byte]int, n)
			for i, u := range col.UUIDs {
				idx[u] = i
			}
			col.UUIDIndex = idx
			cols[name] = col
		}
	}
	return &Dataset{
		Profile:  meta.Profile,
		Root:     meta.Root,
		RowCount: n,
		Columns:  cols,
		Tables:   tables,
	}, nil
}

func shouldSkipChildRow(cols []ColumnSpec, extracted []any, bname string, isTextTable bool) bool {
	if isTextTable {
		for i, c := range cols {
			if c.Strategy == StrategyTextResidual {
				if s, ok := extracted[i].(string); ok && s != "" {
					return false
				}
			}
		}
		return true
	}
	if bname == "" {
		return false
	}
	allBranchNil := true
	for i, c := range cols {
		if c.SubtableBranch == bname && extracted[i] != nil {
			allBranchNil = false
		}
		if req, _ := c.Options["required"].(bool); req && extracted[i] == nil {
			return true
		}
	}
	return allBranchNil
}

func extractNested(obj map[string]any, path []string, fallbackLeaf string) any {
	var cur any = obj
	for i, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		if v, exists := m[key]; exists {
			cur = v
		} else if i == len(path)-1 && fallbackLeaf != "" {
			if fv, fexists := m[fallbackLeaf]; fexists {
				cur = fv
			} else {
				return nil
			}
		} else {
			return nil
		}
	}
	return cur
}

func encodeColumnValues(
	col ColumnSpec, values []any, records []map[string]any, rowIDBytes uint8, reg *BijectiveRegistry,
) ([]byte, error) {
	switch col.Strategy {
	case StrategyUUID:
		out := make([]byte, len(values)*16)
		for i, v := range values {
			if s, ok := v.(string); ok && s != "" {
				u, err := parseUUID(s)
				if err != nil {
					return nil, fmt.Errorf("row %d uuid %q: %w", i, s, err)
				}
				copy(out[i*16:(i+1)*16], u[:])
			}
		}
		return out, nil

	case StrategyBijective:
		codecName, _ := col.Options["codec"].(string)
		codec, ok := reg.Lookup(codecName)
		if !ok {
			return nil, fmt.Errorf("unknown bijective codec %q", codecName)
		}
		return codec.EncodeColumn(values, records, col.Options)

	case StrategyEnum:
		if mode, _ := col.Options["mode"].(string); mode == "presence_bit" {
			flags := make([]bool, len(values))
			for i, v := range values {
				flags[i] = v != nil
			}
			return packBitmask(flags), nil
		}
		return packDictColumn(values), nil

	case StrategyBounded:
		return packDictColumn(values), nil

	case StrategyNumeric:
		prec, _ := col.Options["precision"].(string)
		if prec == "" {
			prec = "f32"
		}
		return packNumericColumn(values, prec)

	case StrategyTimestamp:
		out := make([]byte, len(values)*8)
		for i, v := range values {
			s, _ := v.(string)
			us, err := ParseISO8601Micros(s)
			if err != nil {
				return nil, fmt.Errorf("row %d timestamp %q: %w", i, s, err)
			}
			binary.LittleEndian.PutUint64(out[i*8:(i+1)*8], uint64(us))
		}
		return out, nil

	case StrategyShreddedMap:
		return packShreddedMap(values, rowIDBytes), nil

	case StrategyTextResidual:
		strs := make([]string, len(values))
		for i, v := range values {
			if v != nil {
				strs[i] = fmt.Sprint(v)
			}
		}
		return packStringTable(strs), nil

	default:
		return nil, fmt.Errorf("unsupported strategy %q", col.Strategy)
	}
}

func decodeColumn(
	buf []byte, offset int, n int, rowIDBytes uint8, cm wireColMeta, reg *BijectiveRegistry,
) (ColumnValue, int, error) {
	strat := EncodingStrategy(cm.Strategy)
	switch strat {
	case StrategyUUID:
		end := offset + n*16
		if end > len(buf) {
			return ColumnValue{}, offset, fmt.Errorf("uuid column truncated")
		}
		uuids := make([][16]byte, n)
		for i := 0; i < n; i++ {
			copy(uuids[i][:], buf[offset+i*16:offset+(i+1)*16])
		}
		return ColumnValue{Strategy: strat, UUIDs: uuids}, end, nil

	case StrategyBijective:
		codecName, _ := cm.Options["codec"].(string)
		codec, ok := reg.Lookup(codecName)
		if !ok {
			return ColumnValue{}, offset, fmt.Errorf("unknown bijective codec %q", codecName)
		}
		return codec.DecodeColumn(buf, offset, n)

	case StrategyEnum:
		if mode, _ := cm.Options["mode"].(string); mode == "presence_bit" {
			flags, next, err := unpackBitmask(buf, offset, n)
			if err != nil {
				return ColumnValue{}, offset, err
			}
			return ColumnValue{Strategy: strat, Bools: flags}, next, nil
		}
		dc, next, err := unpackDictColumn(buf, offset)
		if err != nil {
			return ColumnValue{}, offset, err
		}
		return ColumnValue{Strategy: strat, Dict: &dc}, next, nil

	case StrategyBounded:
		dc, next, err := unpackDictColumn(buf, offset)
		if err != nil {
			return ColumnValue{}, offset, err
		}
		return ColumnValue{Strategy: strat, Dict: &dc}, next, nil

	case StrategyNumeric:
		prec, _ := cm.Options["precision"].(string)
		if prec == "" {
			prec = "f32"
		}
		return unpackNumericColumn(buf, offset, n, prec)

	case StrategyTimestamp:
		end := offset + n*8
		if end > len(buf) {
			return ColumnValue{}, offset, fmt.Errorf("timestamp column truncated")
		}
		arr := make([]int64, n)
		for i := 0; i < n; i++ {
			arr[i] = int64(binary.LittleEndian.Uint64(buf[offset+i*8 : offset+(i+1)*8]))
		}
		return ColumnValue{Strategy: strat, Int64s: arr}, end, nil

	case StrategyShreddedMap:
		sm, next, err := unpackShreddedMap(buf, offset, n, rowIDBytes)
		if err != nil {
			return ColumnValue{}, offset, err
		}
		return ColumnValue{Strategy: strat, ShreddedMap: sm}, next, nil

	case StrategyTextResidual:
		strs, next, err := unpackStringTable(buf, offset)
		if err != nil {
			return ColumnValue{}, offset, err
		}
		return ColumnValue{Strategy: strat, Strings: strs}, next, nil

	default:
		return ColumnValue{}, offset, fmt.Errorf("unsupported wire strategy %q", cm.Strategy)
	}
}

func packStringTable(strs []string) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(strs)))
	for _, s := range strs {
		_ = binary.Write(&b, binary.LittleEndian, uint16(len(s)))
		b.WriteString(s)
	}
	return b.Bytes()
}

func unpackStringTable(buf []byte, offset int) ([]string, int, error) {
	if offset+4 > len(buf) {
		return nil, offset, fmt.Errorf("string table count truncated")
	}
	cnt := int(binary.LittleEndian.Uint32(buf[offset : offset+4]))
	offset += 4
	if cnt < 0 || cnt > (len(buf)-offset)/2 {
		return nil, offset, fmt.Errorf("string table count %d exceeds remaining buffer (%d bytes)", cnt, len(buf)-offset)
	}
	out := make([]string, cnt)
	for i := 0; i < cnt; i++ {
		if offset+2 > len(buf) {
			return nil, offset, fmt.Errorf("string table len truncated at %d", i)
		}
		slen := int(binary.LittleEndian.Uint16(buf[offset : offset+2]))
		offset += 2
		if offset+slen > len(buf) {
			return nil, offset, fmt.Errorf("string table body truncated at %d", i)
		}
		out[i] = string(buf[offset : offset+slen])
		offset += slen
	}
	return out, offset, nil
}

func packBitmask(flags []bool) []byte {
	out := make([]byte, (len(flags)+7)/8)
	for i, f := range flags {
		if f {
			out[i>>3] |= 1 << uint(i&7)
		}
	}
	return out
}

func unpackBitmask(buf []byte, offset int, n int) ([]bool, int, error) {
	nBytes := (n + 7) / 8
	if offset+nBytes > len(buf) {
		return nil, offset, fmt.Errorf("bitmask truncated")
	}
	out := make([]bool, n)
	for i := 0; i < n; i++ {
		if buf[offset+(i>>3)]&(1<<uint(i&7)) != 0 {
			out[i] = true
		}
	}
	return out, offset + nBytes, nil
}

func packDictColumn(values []any) []byte {
	vocab := map[string]uint32{}
	var vocabList []string
	ids := make([]uint32, len(values))
	for i, v := range values {
		if v == nil {
			continue
		}
		s := fmt.Sprint(v)
		id, ok := vocab[s]
		if !ok {
			vocabList = append(vocabList, s)
			id = uint32(len(vocabList))
			vocab[s] = id
		}
		ids[i] = id
	}
	flag := uint8(1)
	if len(vocabList) >= 65535 {
		flag = 4
	} else if len(vocabList) >= 255 {
		flag = 2
	}

	var b bytes.Buffer
	b.WriteByte(flag)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(ids)))
	b.Write(packStringTable(vocabList))
	switch flag {
	case 1:
		for _, id := range ids {
			b.WriteByte(byte(id))
		}
	case 2:
		for _, id := range ids {
			_ = binary.Write(&b, binary.LittleEndian, uint16(id))
		}
	case 4:
		for _, id := range ids {
			_ = binary.Write(&b, binary.LittleEndian, id)
		}
	}
	return b.Bytes()
}

func unpackDictColumn(buf []byte, offset int) (DictColumn, int, error) {
	if offset+5 > len(buf) {
		return DictColumn{}, offset, fmt.Errorf("dict header truncated")
	}
	flag := buf[offset]
	cnt := int(binary.LittleEndian.Uint32(buf[offset+1 : offset+5]))
	offset += 5
	vocabList, next, err := unpackStringTable(buf, offset)
	if err != nil {
		return DictColumn{}, offset, err
	}
	offset = next
	itemSize := int(flag)
	if itemSize != 1 && itemSize != 2 && itemSize != 4 {
		return DictColumn{}, offset, fmt.Errorf("invalid dict width flag %d", flag)
	}
	if offset+cnt*itemSize > len(buf) {
		return DictColumn{}, offset, fmt.Errorf("dict ids truncated")
	}
	ids := make([]uint32, cnt)
	switch flag {
	case 1:
		for i := 0; i < cnt; i++ {
			ids[i] = uint32(buf[offset+i])
		}
	case 2:
		for i := 0; i < cnt; i++ {
			ids[i] = uint32(binary.LittleEndian.Uint16(buf[offset+i*2 : offset+i*2+2]))
		}
	case 4:
		for i := 0; i < cnt; i++ {
			ids[i] = binary.LittleEndian.Uint32(buf[offset+i*4 : offset+i*4+4])
		}
	}
	offset += cnt * itemSize
	vocab := make(map[string]uint32, len(vocabList))
	for i, s := range vocabList {
		vocab[s] = uint32(i + 1)
	}
	return DictColumn{Width: flag, IDs: ids, Vocab: vocab, Rev: vocabList}, offset, nil
}

func packNumericColumn(values []any, prec string) ([]byte, error) {
	switch prec {
	case "f32":
		out := make([]byte, len(values)*4)
		for i, v := range values {
			f := toFloat64(v)
			binary.LittleEndian.PutUint32(out[i*4:(i+1)*4], math.Float32bits(float32(f)))
		}
		return out, nil
	case "f64":
		out := make([]byte, len(values)*8)
		for i, v := range values {
			f := toFloat64(v)
			binary.LittleEndian.PutUint64(out[i*8:(i+1)*8], math.Float64bits(f))
		}
		return out, nil
	case "i64":
		out := make([]byte, len(values)*8)
		for i, v := range values {
			binary.LittleEndian.PutUint64(out[i*8:(i+1)*8], uint64(int64(toFloat64(v))))
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported numeric precision %q", prec)
	}
}

func unpackNumericColumn(buf []byte, offset int, n int, prec string) (ColumnValue, int, error) {
	switch prec {
	case "f32":
		end := offset + n*4
		if end > len(buf) {
			return ColumnValue{}, offset, fmt.Errorf("f32 column truncated")
		}
		arr := make([]float32, n)
		for i := 0; i < n; i++ {
			arr[i] = math.Float32frombits(binary.LittleEndian.Uint32(buf[offset+i*4 : offset+(i+1)*4]))
		}
		return ColumnValue{Strategy: StrategyNumeric, Float32s: arr}, end, nil
	case "f64":
		end := offset + n*8
		if end > len(buf) {
			return ColumnValue{}, offset, fmt.Errorf("f64 column truncated")
		}
		arr := make([]float64, n)
		for i := 0; i < n; i++ {
			arr[i] = math.Float64frombits(binary.LittleEndian.Uint64(buf[offset+i*8 : offset+(i+1)*8]))
		}
		return ColumnValue{Strategy: StrategyNumeric, Float64s: arr}, end, nil
	case "i64":
		end := offset + n*8
		if end > len(buf) {
			return ColumnValue{}, offset, fmt.Errorf("i64 column truncated")
		}
		arr := make([]int64, n)
		for i := 0; i < n; i++ {
			arr[i] = int64(binary.LittleEndian.Uint64(buf[offset+i*8 : offset+(i+1)*8]))
		}
		return ColumnValue{Strategy: StrategyNumeric, Int64s: arr}, end, nil
	default:
		return ColumnValue{}, offset, fmt.Errorf("unsupported numeric precision %q", prec)
	}
}

type kvRow struct {
	row int
	val string
}

func packShreddedMap(values []any, rowIDBytes uint8) []byte {
	n := len(values)
	byKey := map[string][]kvRow{}
	for idx, raw := range values {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		for k, v := range m {
			byKey[k] = append(byKey[k], kvRow{row: idx, val: fmt.Sprint(v)})
		}
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(keys)))
	for _, k := range keys {
		pairs := byKey[k]
		cov := 0.0
		if n > 0 {
			cov = float64(len(pairs)) / float64(n)
		}
		distinct := map[string]struct{}{}
		for _, p := range pairs {
			distinct[p.val] = struct{}{}
		}
		switch {
		case len(distinct) == 1 && cov == 1.0:
			b.WriteByte(byte(ShredConstFull))
			b.Write(packStringTable([]string{k, pairs[0].val}))
		case len(distinct) == 1:
			b.WriteByte(byte(ShredConstMask))
			b.Write(packStringTable([]string{k, pairs[0].val}))
			present := make([]bool, n)
			for _, p := range pairs {
				present[p.row] = true
			}
			b.Write(packBitmask(present))
		case cov >= 0.1 && len(distinct) <= 254:
			b.WriteByte(byte(ShredDenseDict))
			b.Write(packStringTable([]string{k}))
			dense := make([]any, n)
			for _, p := range pairs {
				dense[p.row] = p.val
			}
			b.Write(packDictColumn(dense))
		default:
			b.WriteByte(byte(ShredSparseCOO))
			b.Write(packStringTable([]string{k}))
			_ = binary.Write(&b, binary.LittleEndian, uint32(len(pairs)))
			rows := make([]uint32, len(pairs))
			vals := make([]any, len(pairs))
			for i, p := range pairs {
				rows[i] = uint32(p.row)
				vals[i] = p.val
			}
			writeRowIDs(&b, rows, rowIDBytes)
			b.Write(packDictColumn(vals))
		}
	}
	return b.Bytes()
}

func unpackShreddedMap(buf []byte, offset int, n int, rowIDBytes uint8) (map[string]ShreddedKey, int, error) {
	if offset+4 > len(buf) {
		return nil, offset, fmt.Errorf("shredded map count truncated")
	}
	numKeys := int(binary.LittleEndian.Uint32(buf[offset : offset+4]))
	offset += 4
	out := make(map[string]ShreddedKey, numKeys)
	for i := 0; i < numKeys; i++ {
		if offset >= len(buf) {
			return nil, offset, fmt.Errorf("shredded map tag truncated")
		}
		tag := ShreddedKeyKind(buf[offset])
		offset++
		switch tag {
		case ShredConstFull:
			strs, next, err := unpackStringTable(buf, offset)
			if err != nil || len(strs) != 2 {
				return nil, offset, fmt.Errorf("shredded const_full invalid")
			}
			offset = next
			out[strs[0]] = ShreddedKey{Kind: tag, ConstVal: strs[1]}
		case ShredConstMask:
			strs, next, err := unpackStringTable(buf, offset)
			if err != nil || len(strs) != 2 {
				return nil, offset, fmt.Errorf("shredded const_mask invalid")
			}
			mask, next2, err := unpackBitmask(buf, next, n)
			if err != nil {
				return nil, next, err
			}
			offset = next2
			out[strs[0]] = ShreddedKey{Kind: tag, ConstVal: strs[1], Mask: mask}
		case ShredDenseDict:
			strs, next, err := unpackStringTable(buf, offset)
			if err != nil || len(strs) != 1 {
				return nil, offset, fmt.Errorf("shredded dense_dict invalid")
			}
			dc, next2, err := unpackDictColumn(buf, next)
			if err != nil {
				return nil, next, err
			}
			offset = next2
			out[strs[0]] = ShreddedKey{Kind: tag, Dict: dc}
		case ShredSparseCOO:
			strs, next, err := unpackStringTable(buf, offset)
			if err != nil || len(strs) != 1 {
				return nil, offset, fmt.Errorf("shredded sparse_coo invalid")
			}
			if next+4 > len(buf) {
				return nil, next, fmt.Errorf("shredded sparse_coo count truncated")
			}
			cnt := int(binary.LittleEndian.Uint32(buf[next : next+4]))
			rows, next2, err := readRowIDs(buf, next+4, cnt, rowIDBytes)
			if err != nil {
				return nil, next, err
			}
			dc, next3, err := unpackDictColumn(buf, next2)
			if err != nil {
				return nil, next2, err
			}
			offset = next3
			out[strs[0]] = ShreddedKey{Kind: tag, Rows: rows, Dict: dc}
		default:
			return nil, offset, fmt.Errorf("unknown shredded map tag %d", tag)
		}
	}
	return out, offset, nil
}

func writeRowIDs(b *bytes.Buffer, rows []uint32, width uint8) {
	if width == 2 {
		for _, r := range rows {
			_ = binary.Write(b, binary.LittleEndian, uint16(r))
		}
		return
	}
	for _, r := range rows {
		_ = binary.Write(b, binary.LittleEndian, r)
	}
}

func readRowIDs(buf []byte, offset int, cnt int, width uint8) ([]uint32, int, error) {
	w := int(width)
	if offset+cnt*w > len(buf) {
		return nil, offset, fmt.Errorf("row_ids truncated")
	}
	out := make([]uint32, cnt)
	if width == 2 {
		for i := 0; i < cnt; i++ {
			out[i] = uint32(binary.LittleEndian.Uint16(buf[offset+i*2 : offset+i*2+2]))
		}
	} else {
		for i := 0; i < cnt; i++ {
			out[i] = binary.LittleEndian.Uint32(buf[offset+i*4 : offset+i*4+4])
		}
	}
	return out, offset + cnt*w, nil
}

func toFloat64(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	default:
		return 0
	}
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
