package projection

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
)

// Decode reads a self-describing QPP binary blob strictly from bytes.
func Decode(blob []byte, reg *BijectiveRegistry) (*Dataset, error) {
	dec := newProjectionDecoder(blob, reg)
	header, err := dec.readHeader()
	if err != nil {
		return nil, err
	}
	columns, err := dec.decodeRootColumns(header)
	if err != nil {
		return nil, err
	}
	tables, err := dec.decodeChildTables(header)
	if err != nil {
		return nil, err
	}
	if err := dec.verifyEOF(); err != nil {
		return nil, err
	}
	return buildDataset(header, columns, tables), nil
}

type wireHeader struct {
	rowCount   int
	rowIDBytes uint8
	meta       wireMeta
}

type projectionDecoder struct {
	reader *wireReader
	reg    *BijectiveRegistry
}

func newProjectionDecoder(blob []byte, reg *BijectiveRegistry) *projectionDecoder {
	if reg == nil {
		reg = NewRegistry()
	}
	return &projectionDecoder{
		reader: newWireReader(blob),
		reg:    reg,
	}
}

func (d *projectionDecoder) readHeader() (wireHeader, error) {
	hdrBytes, err := d.reader.readBytes(headerFixedSize, "blob too short")
	if err != nil {
		return wireHeader{}, fmt.Errorf("blob too short: %d bytes", len(d.reader.buf))
	}
	if !bytes.Equal(hdrBytes[:8], MagicQPP[:]) {
		return wireHeader{}, fmt.Errorf("bad magic: %q (expected %q)", hdrBytes[:8], MagicQPP[:])
	}
	n := int(binary.LittleEndian.Uint32(hdrBytes[8:12]))
	rowIDBytes := hdrBytes[12]
	metaLen := int(binary.LittleEndian.Uint32(hdrBytes[13:headerFixedSize]))

	metaBytes, err := d.reader.readBytes(metaLen, "metadata truncated")
	if err != nil {
		return wireHeader{}, fmt.Errorf("metadata truncated: need %d bytes, have %d", metaLen, d.reader.remaining())
	}
	var meta wireMeta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return wireHeader{}, fmt.Errorf("unmarshal wire metadata: %w", err)
	}
	d.reader.rowIDBytes = rowIDBytes
	return wireHeader{rowCount: n, rowIDBytes: rowIDBytes, meta: meta}, nil
}

func (d *projectionDecoder) decodeRootColumns(header wireHeader) (map[string]ColumnValue, error) {
	cols := make(map[string]ColumnValue, len(header.meta.RootCols))
	for _, cm := range header.meta.RootCols {
		val, err := d.decodeColumn(header.rowCount, cm)
		if err != nil {
			return nil, fmt.Errorf("decode root column %q: %w", cm.Path, err)
		}
		cols[cm.Path] = val
	}
	return cols, nil
}

func (d *projectionDecoder) decodeChildTables(header wireHeader) (map[string]ChildTable, error) {
	tables := make(map[string]ChildTable, len(header.meta.ChildTables))
	for _, tm := range header.meta.ChildTables {
		tbl, err := d.decodeOneChildTable(tm)
		if err != nil {
			return nil, err
		}
		tables[tm.Name] = tbl
	}
	return tables, nil
}

func (d *projectionDecoder) decodeOneChildTable(tm wireTableMeta) (ChildTable, error) {
	rowIDs, err := d.reader.readRowIDs(tm.RowCount)
	if err != nil {
		return ChildTable{}, fmt.Errorf("decode table %q row_ids: %w", tm.Name, err)
	}
	tcols := make(map[string]ColumnValue, len(tm.Cols))
	for _, cm := range tm.Cols {
		val, err := d.decodeColumn(tm.RowCount, cm)
		if err != nil {
			return ChildTable{}, fmt.Errorf("decode table %q col %q: %w", tm.Name, cm.Path, err)
		}
		tcols[cm.Path] = val
	}
	return ChildTable{Name: tm.Name, Count: tm.RowCount, RowIDs: rowIDs, Columns: tcols}, nil
}

func (d *projectionDecoder) verifyEOF() error {
	if d.reader.offset != len(d.reader.buf) {
		return fmt.Errorf("trailing bytes after decode: consumed %d / %d", d.reader.offset, len(d.reader.buf))
	}
	return nil
}

func buildDataset(header wireHeader, cols map[string]ColumnValue, tables map[string]ChildTable) *Dataset {
	buildUUIDIndexes(cols, header.rowCount)
	return &Dataset{
		Profile:  header.meta.Profile,
		Root:     header.meta.Root,
		RowCount: header.rowCount,
		Columns:  cols,
		Tables:   tables,
	}
}

func buildUUIDIndexes(cols map[string]ColumnValue, n int) {
	for name, col := range cols {
		if col.Strategy != StrategyUUID || len(col.UUIDs) != n {
			continue
		}
		idx := make(map[[16]byte]int, n)
		for i, u := range col.UUIDs {
			idx[u] = i
		}
		col.UUIDIndex = idx
		cols[name] = col
	}
}

func (d *projectionDecoder) decodeColumn(n int, cm wireColMeta) (ColumnValue, error) {
	strat := EncodingStrategy(cm.Strategy)
	switch strat {
	case StrategyUUID:
		return d.reader.readUUIDColumn(n)
	case StrategyBijective:
		return d.decodeBijectiveColumn(n, cm.Options)
	case StrategyEnum:
		return d.reader.readEnumColumn(n, cm.Options)
	case StrategyDict, StrategyDictionary, StrategyBounded:
		return d.reader.readDictColumnVal(strat.Canonical())
	case StrategyNumeric:
		return d.reader.readNumericColumn(n, numericPrecision(cm.Options))
	case StrategyTimestamp:
		return d.reader.readTimestampColumn(n)
	case StrategyShreddedMap:
		sm, err := d.reader.readShreddedMap(n)
		return ColumnValue{Strategy: strat, ShreddedMap: sm}, err
	case StrategyTextResidual:
		strs, err := d.reader.readStringTable()
		return ColumnValue{Strategy: strat, Strings: strs}, err
	default:
		return ColumnValue{}, fmt.Errorf("unsupported wire strategy %q", cm.Strategy)
	}
}

func (d *projectionDecoder) decodeBijectiveColumn(n int, opts map[string]any) (ColumnValue, error) {
	codecName, _ := opts["codec"].(string)
	codec, ok := d.reg.Lookup(codecName)
	if !ok {
		return ColumnValue{}, fmt.Errorf("unknown bijective codec %q", codecName)
	}
	val, next, err := codec.DecodeColumn(d.reader.buf, d.reader.offset, n)
	if err != nil {
		return ColumnValue{}, err
	}
	d.reader.offset = next
	return val, nil
}

// --- Leaf wire reader ---

type wireReader struct {
	buf        []byte
	offset     int
	rowIDBytes uint8
}

func newWireReader(buf []byte) *wireReader {
	return &wireReader{buf: buf}
}

func (r *wireReader) remaining() int {
	return len(r.buf) - r.offset
}

func (r *wireReader) readBytes(n int, errMsg string) ([]byte, error) {
	if n < 0 || r.offset+n > len(r.buf) {
		return nil, fmt.Errorf("%s", errMsg)
	}
	out := r.buf[r.offset : r.offset+n]
	r.offset += n
	return out, nil
}

func (r *wireReader) readByte(errMsg string) (byte, error) {
	if r.offset >= len(r.buf) {
		return 0, fmt.Errorf("%s", errMsg)
	}
	b := r.buf[r.offset]
	r.offset++
	return b, nil
}

func (r *wireReader) readUint16(errMsg string) (uint16, error) {
	b, err := r.readBytes(2, errMsg)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint16(b), nil
}

func (r *wireReader) readUint32(errMsg string) (uint32, error) {
	b, err := r.readBytes(4, errMsg)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}

func (r *wireReader) readUUIDColumn(n int) (ColumnValue, error) {
	raw, err := r.readBytes(n*16, "uuid column truncated")
	if err != nil {
		return ColumnValue{}, err
	}
	uuids := make([][16]byte, n)
	for i := 0; i < n; i++ {
		copy(uuids[i][:], raw[i*16:(i+1)*16])
	}
	return ColumnValue{Strategy: StrategyUUID, UUIDs: uuids}, nil
}

func (r *wireReader) readEnumColumn(n int, opts map[string]any) (ColumnValue, error) {
	if mode, _ := opts["mode"].(string); mode == "presence_bit" {
		flags, err := r.readBitmask(n)
		return ColumnValue{Strategy: StrategyEnum, Bools: flags}, err
	}
	return r.readDictColumnVal(StrategyEnum)
}

func (r *wireReader) readDictColumnVal(strat EncodingStrategy) (ColumnValue, error) {
	dc, err := r.readDictColumn()
	if err != nil {
		return ColumnValue{}, err
	}
	return ColumnValue{Strategy: strat, Dict: &dc}, nil
}

func (r *wireReader) readTimestampColumn(n int) (ColumnValue, error) {
	raw, err := r.readBytes(n*8, "timestamp column truncated")
	if err != nil {
		return ColumnValue{}, err
	}
	arr := make([]int64, n)
	for i := 0; i < n; i++ {
		arr[i] = int64(binary.LittleEndian.Uint64(raw[i*8 : (i+1)*8]))
	}
	return ColumnValue{Strategy: StrategyTimestamp, Int64s: arr}, nil
}

func (r *wireReader) readStringTable() ([]string, error) {
	rawCnt, err := r.readUint32("string table count truncated")
	if err != nil {
		return nil, err
	}
	cnt := int(rawCnt)
	if cnt < 0 || cnt > r.remaining()/2 {
		return nil, fmt.Errorf("string table count %d exceeds remaining buffer (%d bytes)", cnt, r.remaining())
	}
	out := make([]string, cnt)
	for i := 0; i < cnt; i++ {
		slen, err := r.readUint16(fmt.Sprintf("string table len truncated at %d", i))
		if err != nil {
			return nil, err
		}
		body, err := r.readBytes(int(slen), fmt.Sprintf("string table body truncated at %d", i))
		if err != nil {
			return nil, err
		}
		out[i] = string(body)
	}
	return out, nil
}

func (r *wireReader) readBitmask(n int) ([]bool, error) {
	raw, err := r.readBytes((n+7)/8, "bitmask truncated")
	if err != nil {
		return nil, err
	}
	out := make([]bool, n)
	for i := 0; i < n; i++ {
		if raw[i>>3]&(1<<uint(i&7)) != 0 {
			out[i] = true
		}
	}
	return out, nil
}

func (r *wireReader) readDictColumn() (DictColumn, error) {
	hdr, err := r.readBytes(5, "dict header truncated")
	if err != nil {
		return DictColumn{}, err
	}
	flag := hdr[0]
	cnt := int(binary.LittleEndian.Uint32(hdr[1:5]))
	vocabList, err := r.readStringTable()
	if err != nil {
		return DictColumn{}, err
	}
	ids, err := r.readDictIDs(cnt, flag)
	if err != nil {
		return DictColumn{}, err
	}
	vocab := make(map[string]uint32, len(vocabList))
	for i, s := range vocabList {
		vocab[s] = uint32(i + 1)
	}
	return DictColumn{Width: flag, IDs: ids, Vocab: vocab, Rev: vocabList}, nil
}

func (r *wireReader) readDictIDs(cnt int, flag uint8) ([]uint32, error) {
	itemSize := int(flag)
	if itemSize != 1 && itemSize != 2 && itemSize != 4 {
		return nil, fmt.Errorf("invalid dict width flag %d", flag)
	}
	raw, err := r.readBytes(cnt*itemSize, "dict ids truncated")
	if err != nil {
		return nil, err
	}
	ids := make([]uint32, cnt)
	switch flag {
	case 1:
		for i := 0; i < cnt; i++ {
			ids[i] = uint32(raw[i])
		}
	case 2:
		for i := 0; i < cnt; i++ {
			ids[i] = uint32(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
		}
	case 4:
		for i := 0; i < cnt; i++ {
			ids[i] = binary.LittleEndian.Uint32(raw[i*4 : i*4+4])
		}
	}
	return ids, nil
}

func (r *wireReader) readNumericColumn(n int, prec string) (ColumnValue, error) {
	switch prec {
	case "f32":
		return r.readFloat32Column(n)
	case "f64":
		return r.readFloat64Column(n)
	case "i64":
		return r.readInt64Column(n)
	default:
		return ColumnValue{}, fmt.Errorf("unsupported numeric precision %q", prec)
	}
}

func (r *wireReader) readFloat32Column(n int) (ColumnValue, error) {
	raw, err := r.readBytes(n*4, "f32 column truncated")
	if err != nil {
		return ColumnValue{}, err
	}
	arr := make([]float32, n)
	for i := 0; i < n; i++ {
		arr[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : (i+1)*4]))
	}
	return ColumnValue{Strategy: StrategyNumeric, Float32s: arr}, nil
}

func (r *wireReader) readFloat64Column(n int) (ColumnValue, error) {
	raw, err := r.readBytes(n*8, "f64 column truncated")
	if err != nil {
		return ColumnValue{}, err
	}
	arr := make([]float64, n)
	for i := 0; i < n; i++ {
		arr[i] = math.Float64frombits(binary.LittleEndian.Uint64(raw[i*8 : (i+1)*8]))
	}
	return ColumnValue{Strategy: StrategyNumeric, Float64s: arr}, nil
}

func (r *wireReader) readInt64Column(n int) (ColumnValue, error) {
	raw, err := r.readBytes(n*8, "i64 column truncated")
	if err != nil {
		return ColumnValue{}, err
	}
	arr := make([]int64, n)
	for i := 0; i < n; i++ {
		arr[i] = int64(binary.LittleEndian.Uint64(raw[i*8 : (i+1)*8]))
	}
	return ColumnValue{Strategy: StrategyNumeric, Int64s: arr}, nil
}

func (r *wireReader) readShreddedMap(n int) (map[string]ShreddedKey, error) {
	rawKeys, err := r.readUint32("shredded map count truncated")
	if err != nil {
		return nil, err
	}
	numKeys := int(rawKeys)
	out := make(map[string]ShreddedKey, numKeys)
	for i := 0; i < numKeys; i++ {
		entry, err := r.readShreddedEntry(n)
		if err != nil {
			return nil, err
		}
		out[entry.key] = entry.val
	}
	return out, nil
}

type decodedShreddedEntry struct {
	key string
	val ShreddedKey
}

func (r *wireReader) readShreddedEntry(n int) (decodedShreddedEntry, error) {
	rawTag, err := r.readByte("shredded map tag truncated")
	if err != nil {
		return decodedShreddedEntry{}, err
	}
	tag := ShreddedKeyKind(rawTag)
	switch tag {
	case ShredConstFull:
		return r.readShredConstFull()
	case ShredConstMask:
		return r.readShredConstMask(n)
	case ShredDenseDict:
		return r.readShredDenseDict()
	case ShredSparseCOO:
		return r.readShredSparseCOO()
	default:
		return decodedShreddedEntry{}, fmt.Errorf("unknown shredded map tag %d", tag)
	}
}

func (r *wireReader) readShredConstFull() (decodedShreddedEntry, error) {
	strs, err := r.readStringTable()
	if err != nil || len(strs) != 2 {
		return decodedShreddedEntry{}, fmt.Errorf("shredded const_full invalid")
	}
	return decodedShreddedEntry{
		key: strs[0],
		val: ShreddedKey{Kind: ShredConstFull, ConstVal: strs[1]},
	}, nil
}

func (r *wireReader) readShredConstMask(n int) (decodedShreddedEntry, error) {
	strs, err := r.readStringTable()
	if err != nil || len(strs) != 2 {
		return decodedShreddedEntry{}, fmt.Errorf("shredded const_mask invalid")
	}
	mask, err := r.readBitmask(n)
	if err != nil {
		return decodedShreddedEntry{}, err
	}
	return decodedShreddedEntry{
		key: strs[0],
		val: ShreddedKey{Kind: ShredConstMask, ConstVal: strs[1], Mask: mask},
	}, nil
}

func (r *wireReader) readShredDenseDict() (decodedShreddedEntry, error) {
	strs, err := r.readStringTable()
	if err != nil || len(strs) != 1 {
		return decodedShreddedEntry{}, fmt.Errorf("shredded dense_dict invalid")
	}
	dc, err := r.readDictColumn()
	if err != nil {
		return decodedShreddedEntry{}, err
	}
	return decodedShreddedEntry{
		key: strs[0],
		val: ShreddedKey{Kind: ShredDenseDict, Dict: dc},
	}, nil
}

func (r *wireReader) readShredSparseCOO() (decodedShreddedEntry, error) {
	strs, err := r.readStringTable()
	if err != nil || len(strs) != 1 {
		return decodedShreddedEntry{}, fmt.Errorf("shredded sparse_coo invalid")
	}
	rawCnt, err := r.readUint32("shredded sparse_coo count truncated")
	if err != nil {
		return decodedShreddedEntry{}, err
	}
	rows, err := r.readRowIDs(int(rawCnt))
	if err != nil {
		return decodedShreddedEntry{}, err
	}
	dc, err := r.readDictColumn()
	if err != nil {
		return decodedShreddedEntry{}, err
	}
	return decodedShreddedEntry{
		key: strs[0],
		val: ShreddedKey{Kind: ShredSparseCOO, Rows: rows, Dict: dc},
	}, nil
}

func (r *wireReader) readRowIDs(cnt int) ([]uint32, error) {
	w := int(r.rowIDBytes)
	raw, err := r.readBytes(cnt*w, "row_ids truncated")
	if err != nil {
		return nil, err
	}
	out := make([]uint32, cnt)
	if r.rowIDBytes == 2 {
		for i := 0; i < cnt; i++ {
			out[i] = uint32(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
		}
		return out, nil
	}
	for i := 0; i < cnt; i++ {
		out[i] = binary.LittleEndian.Uint32(raw[i*4 : i*4+4])
	}
	return out, nil
}
