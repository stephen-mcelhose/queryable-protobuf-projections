package projection

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"sort"
)

// Encode serializes JSON-decoded records into a self-describing QPP binary blob.
func Encode(plan CompiledPlan, records []map[string]any, reg *BijectiveRegistry) (EncodeResult, error) {
	enc := newProjectionEncoder(plan, records, reg)
	rootMeta, err := enc.encodeRootColumns()
	if err != nil {
		return EncodeResult{}, err
	}
	childMeta, err := enc.encodeChildTables()
	if err != nil {
		return EncodeResult{}, err
	}
	return enc.sealBlob(rootMeta, childMeta)
}

type projectionEncoder struct {
	plan    CompiledPlan
	records []map[string]any
	grouped groupedPlan
	reg     *BijectiveRegistry
	writer  *wireWriter
	comp    map[string]int
}

func newProjectionEncoder(plan CompiledPlan, records []map[string]any, reg *BijectiveRegistry) *projectionEncoder {
	if reg == nil {
		reg = NewRegistry()
	}
	return &projectionEncoder{
		plan:    plan,
		records: records,
		grouped: groupPlanColumns(plan.Columns),
		reg:     reg,
		writer:  newWireWriter(rowIDWidthForCount(len(records))),
		comp:    make(map[string]int),
	}
}

func rowIDWidthForCount(n int) uint8 {
	if n >= 65536 {
		return 4
	}
	return 2
}

func (e *projectionEncoder) encodeRootColumns() ([]wireColMeta, error) {
	rootMeta := make([]wireColMeta, 0, len(e.grouped.rootCols))
	for _, col := range e.grouped.rootCols {
		vals := extractRootValues(e.records, col)
		start := e.writer.len()
		if err := e.encodeColumn(col, vals); err != nil {
			return nil, fmt.Errorf("encode root column %q: %w", col.ProtoPath, err)
		}
		e.comp[col.ProtoPath] = e.writer.len() - start
		rootMeta = append(rootMeta, toWireColMeta(col))
	}
	return rootMeta, nil
}

func (e *projectionEncoder) encodeChildTables() ([]wireTableMeta, error) {
	repRoots := sortedKeys(e.grouped.repJSONKey)
	var childMeta []wireTableMeta
	for _, repRoot := range repRoots {
		branches := e.grouped.branchesFor(repRoot)
		for _, bname := range branches {
			tm, err := e.encodeChildBranch(repRoot, bname)
			if err != nil {
				return nil, err
			}
			childMeta = append(childMeta, tm)
		}
	}
	return childMeta, nil
}

func (e *projectionEncoder) encodeChildBranch(repRoot, bname string) (wireTableMeta, error) {
	spec := e.grouped.resolveBranch(repRoot, bname)
	rowIDs, colVals := collectChildRows(e.records, spec)

	start := e.writer.len()
	e.writer.writeRowIDs(rowIDs)
	tCols := make([]wireColMeta, 0, len(spec.cols))
	for i, c := range spec.cols {
		if err := e.encodeColumn(c, colVals[i]); err != nil {
			return wireTableMeta{}, fmt.Errorf("encode child %s.%s: %w", spec.tableName, c.ProtoPath, err)
		}
		tCols = append(tCols, toWireColMeta(c))
	}
	e.comp[spec.tableName] = e.writer.len() - start
	return wireTableMeta{
		Name:         spec.tableName,
		RepeatedRoot: repRoot,
		OneofBranch:  bname,
		RowCount:     len(rowIDs),
		Cols:         tCols,
	}, nil
}

func (e *projectionEncoder) sealBlob(rootMeta []wireColMeta, childMeta []wireTableMeta) (EncodeResult, error) {
	metaBytes, err := json.Marshal(wireMeta{
		Profile:     e.plan.Profile,
		Root:        e.plan.RootShortName,
		RootCols:    rootMeta,
		ChildTables: childMeta,
	})
	if err != nil {
		return EncodeResult{}, fmt.Errorf("marshal wire metadata: %w", err)
	}

	payload := e.writer.bytes()
	var out bytes.Buffer
	out.Grow(headerFixedSize + len(metaBytes) + len(payload))
	out.Write(MagicQPP[:])
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(e.records)))
	out.WriteByte(e.writer.rowIDBytes)
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(metaBytes)))
	out.Write(metaBytes)
	e.comp["_header_and_meta"] = out.Len()
	out.Write(payload)
	return EncodeResult{Blob: out.Bytes(), ComponentBytes: e.comp}, nil
}

func (e *projectionEncoder) encodeColumn(col ColumnSpec, values []any) error {
	switch col.Strategy {
	case StrategyUUID:
		return e.writer.writeUUIDs(values)
	case StrategyBijective:
		return e.encodeBijective(col, values)
	case StrategyEnum:
		e.writer.writeEnum(values, col.Options)
		return nil
	case StrategyDict, StrategyDictionary, StrategyBounded:
		e.writer.writeDict(values)
		return nil
	case StrategyNumeric:
		return e.writer.writeNumeric(values, numericPrecision(col.Options))
	case StrategyTimestamp:
		return e.writer.writeTimestamps(values)
	case StrategyShreddedMap:
		e.writer.writeShreddedMap(values)
		return nil
	case StrategyTextResidual:
		e.writer.writeTextResidual(values)
		return nil
	default:
		return fmt.Errorf("unsupported strategy %q", col.Strategy)
	}
}

func (e *projectionEncoder) encodeBijective(col ColumnSpec, values []any) error {
	codecName, _ := col.Options["codec"].(string)
	codec, ok := e.reg.Lookup(codecName)
	if !ok {
		return fmt.Errorf("unknown bijective codec %q", codecName)
	}
	raw, err := codec.EncodeColumn(values, e.records, col.Options)
	if err != nil {
		return err
	}
	e.writer.writeRaw(raw)
	return nil
}

func toWireColMeta(col ColumnSpec) wireColMeta {
	return wireColMeta{Path: col.ProtoPath, Strategy: string(col.Strategy), Options: col.Options}
}

// --- Plan grouping & record extraction ---

type groupedPlan struct {
	rootCols       []ColumnSpec
	repShared      map[string][]ColumnSpec
	repBranches    map[string]map[string][]ColumnSpec
	repBranchOrder map[string][]string
	repJSONKey     map[string]string
	branchJSONKey  map[string]string
}

type childBranchSpec struct {
	tableName string
	repJSON   string
	branch    string
	branchKey string
	cols      []ColumnSpec
}

func groupPlanColumns(columns []ColumnSpec) groupedPlan {
	gp := groupedPlan{
		repShared:      map[string][]ColumnSpec{},
		repBranches:    map[string]map[string][]ColumnSpec{},
		repBranchOrder: map[string][]string{},
		repJSONKey:     map[string]string{},
		branchJSONKey:  map[string]string{},
	}
	for _, col := range columns {
		if col.RepeatedRoot == "" {
			gp.rootCols = append(gp.rootCols, col)
			continue
		}
		gp.addRepeatedColumn(col)
	}
	return gp
}

func (gp *groupedPlan) addRepeatedColumn(col ColumnSpec) {
	gp.repJSONKey[col.RepeatedRoot] = col.RepeatedJSONKey
	if col.SubtableBranch == "" {
		gp.repShared[col.RepeatedRoot] = append(gp.repShared[col.RepeatedRoot], col)
		return
	}
	if gp.repBranches[col.RepeatedRoot] == nil {
		gp.repBranches[col.RepeatedRoot] = map[string][]ColumnSpec{}
	}
	if _, exists := gp.repBranches[col.RepeatedRoot][col.SubtableBranch]; !exists {
		gp.repBranchOrder[col.RepeatedRoot] = append(gp.repBranchOrder[col.RepeatedRoot], col.SubtableBranch)
	}
	gp.repBranches[col.RepeatedRoot][col.SubtableBranch] = append(gp.repBranches[col.RepeatedRoot][col.SubtableBranch], col)
	gp.branchJSONKey[col.RepeatedRoot+":"+col.SubtableBranch] = col.SubtableJSONKey
}

func (gp groupedPlan) branchesFor(repRoot string) []string {
	branches := gp.repBranchOrder[repRoot]
	if len(branches) == 0 {
		return []string{""}
	}
	return branches
}

func (gp groupedPlan) resolveBranch(repRoot, bname string) childBranchSpec {
	if bname == "" {
		return childBranchSpec{
			tableName: repRoot,
			repJSON:   gp.repJSONKey[repRoot],
			cols:      gp.repShared[repRoot],
		}
	}
	tableName := repRoot + ":" + bname
	cols := append(append([]ColumnSpec(nil), gp.repShared[repRoot]...), gp.repBranches[repRoot][bname]...)
	return childBranchSpec{
		tableName: tableName,
		repJSON:   gp.repJSONKey[repRoot],
		branch:    bname,
		branchKey: gp.branchJSONKey[tableName],
		cols:      cols,
	}
}

func extractRootValues(records []map[string]any, col ColumnSpec) []any {
	fb, _ := col.Options["fallback_json"].(string)
	vals := make([]any, len(records))
	for i, rec := range records {
		vals[i] = extractNested(rec, col.JSONPath, fb)
	}
	return vals
}

func collectChildRows(records []map[string]any, spec childBranchSpec) ([]uint32, [][]any) {
	isTextTable := hasTextResidualColumn(spec.cols)
	var rowIDs []uint32
	colVals := make([][]any, len(spec.cols))
	for rIdx, rec := range records {
		rawItems, ok := rec[spec.repJSON].([]any)
		if !ok || len(rawItems) == 0 {
			continue
		}
		appendRecordChildItems(uint32(rIdx), rawItems, spec, isTextTable, &rowIDs, colVals)
	}
	return rowIDs, colVals
}

func appendRecordChildItems(
	rIdx uint32, rawItems []any, spec childBranchSpec, isTextTable bool,
	rowIDs *[]uint32, colVals [][]any,
) {
	for _, item := range rawItems {
		elem, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if spec.branchKey != "" {
			if _, has := elem[spec.branchKey]; !has {
				continue
			}
		}
		extracted := extractChildRowValues(elem, spec.cols)
		if shouldSkipChildRow(spec.cols, extracted, spec.branch, isTextTable) {
			continue
		}
		*rowIDs = append(*rowIDs, rIdx)
		for i, v := range extracted {
			colVals[i] = append(colVals[i], v)
		}
	}
}

func hasTextResidualColumn(cols []ColumnSpec) bool {
	for _, c := range cols {
		if c.Strategy == StrategyTextResidual {
			return true
		}
	}
	return false
}

func extractChildRowValues(elem map[string]any, cols []ColumnSpec) []any {
	extracted := make([]any, len(cols))
	for i, c := range cols {
		fb, _ := c.Options["fallback_json"].(string)
		extracted[i] = extractNested(elem, c.JSONPath[1:], fb)
	}
	return extracted
}

func shouldSkipChildRow(cols []ColumnSpec, extracted []any, bname string, isTextTable bool) bool {
	if isTextTable {
		return !hasNonEmptyTextResidual(cols, extracted)
	}
	if bname == "" {
		return false
	}
	return shouldSkipTypedBranch(cols, extracted, bname)
}

func hasNonEmptyTextResidual(cols []ColumnSpec, extracted []any) bool {
	for i, c := range cols {
		if c.Strategy != StrategyTextResidual {
			continue
		}
		if s, ok := extracted[i].(string); ok && s != "" {
			return true
		}
	}
	return false
}

func shouldSkipTypedBranch(cols []ColumnSpec, extracted []any, bname string) bool {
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

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// --- Leaf wire writer ---

type wireWriter struct {
	buf        bytes.Buffer
	rowIDBytes uint8
}

func newWireWriter(rowIDBytes uint8) *wireWriter {
	return &wireWriter{rowIDBytes: rowIDBytes}
}

func (w *wireWriter) len() int      { return w.buf.Len() }
func (w *wireWriter) bytes() []byte { return w.buf.Bytes() }
func (w *wireWriter) writeRaw(b []byte) {
	w.buf.Write(b)
}

func (w *wireWriter) writeUUIDs(values []any) error {
	out := make([]byte, len(values)*16)
	for i, v := range values {
		s, ok := v.(string)
		if !ok || s == "" {
			continue
		}
		u, err := parseUUID(s)
		if err != nil {
			return fmt.Errorf("row %d uuid %q: %w", i, s, err)
		}
		copy(out[i*16:(i+1)*16], u[:])
	}
	w.buf.Write(out)
	return nil
}

func (w *wireWriter) writeEnum(values []any, opts map[string]any) {
	if mode, _ := opts["mode"].(string); mode == "presence_bit" {
		flags := make([]bool, len(values))
		for i, v := range values {
			flags[i] = v != nil
		}
		w.writeBitmask(flags)
		return
	}
	w.writeDict(values)
}

func (w *wireWriter) writeTimestamps(values []any) error {
	out := make([]byte, len(values)*8)
	for i, v := range values {
		s, _ := v.(string)
		us, err := ParseISO8601Micros(s)
		if err != nil {
			return fmt.Errorf("row %d timestamp %q: %w", i, s, err)
		}
		binary.LittleEndian.PutUint64(out[i*8:(i+1)*8], uint64(us))
	}
	w.buf.Write(out)
	return nil
}

func (w *wireWriter) writeTextResidual(values []any) {
	strs := make([]string, len(values))
	for i, v := range values {
		if v != nil {
			strs[i] = fmt.Sprint(v)
		}
	}
	w.writeStringTable(strs)
}

func (w *wireWriter) writeStringTable(strs []string) {
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(len(strs)))
	for _, s := range strs {
		_ = binary.Write(&w.buf, binary.LittleEndian, uint16(len(s)))
		w.buf.WriteString(s)
	}
}

func (w *wireWriter) writeBitmask(flags []bool) {
	out := make([]byte, (len(flags)+7)/8)
	for i, f := range flags {
		if f {
			out[i>>3] |= 1 << uint(i&7)
		}
	}
	w.buf.Write(out)
}

func (w *wireWriter) writeDict(values []any) {
	vocabList, ids := internDictValues(values)
	flag := dictWidthFlag(len(vocabList))
	w.buf.WriteByte(flag)
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(len(ids)))
	w.writeStringTable(vocabList)
	w.writeDictIDs(ids, flag)
}

func internDictValues(values []any) ([]string, []uint32) {
	vocab := make(map[string]uint32)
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
	return vocabList, ids
}

func dictWidthFlag(vocabLen int) uint8 {
	switch {
	case vocabLen >= 65535:
		return 4
	case vocabLen >= 255:
		return 2
	default:
		return 1
	}
}

func (w *wireWriter) writeDictIDs(ids []uint32, flag uint8) {
	switch flag {
	case 1:
		for _, id := range ids {
			w.buf.WriteByte(byte(id))
		}
	case 2:
		for _, id := range ids {
			_ = binary.Write(&w.buf, binary.LittleEndian, uint16(id))
		}
	case 4:
		for _, id := range ids {
			_ = binary.Write(&w.buf, binary.LittleEndian, id)
		}
	}
}

func (w *wireWriter) writeNumeric(values []any, prec string) error {
	switch prec {
	case "f32":
		out := make([]byte, len(values)*4)
		for i, v := range values {
			binary.LittleEndian.PutUint32(out[i*4:(i+1)*4], math.Float32bits(float32(toFloat64(v))))
		}
		w.buf.Write(out)
		return nil
	case "f64":
		out := make([]byte, len(values)*8)
		for i, v := range values {
			binary.LittleEndian.PutUint64(out[i*8:(i+1)*8], math.Float64bits(toFloat64(v)))
		}
		w.buf.Write(out)
		return nil
	case "i64":
		out := make([]byte, len(values)*8)
		for i, v := range values {
			binary.LittleEndian.PutUint64(out[i*8:(i+1)*8], uint64(int64(toFloat64(v))))
		}
		w.buf.Write(out)
		return nil
	default:
		return fmt.Errorf("unsupported numeric precision %q", prec)
	}
}

type kvRow struct {
	row int
	val string
}

func (w *wireWriter) writeShreddedMap(values []any) {
	n := len(values)
	byKey, keys := collectShreddedMapPairs(values)
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(len(keys)))
	for _, k := range keys {
		w.writeShreddedKey(k, byKey[k], n)
	}
}

func collectShreddedMapPairs(values []any) (map[string][]kvRow, []string) {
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
	return byKey, keys
}

func (w *wireWriter) writeShreddedKey(k string, pairs []kvRow, n int) {
	cov := 0.0
	if n > 0 {
		cov = float64(len(pairs)) / float64(n)
	}
	distinct := countDistinctVals(pairs)
	switch {
	case distinct == 1 && cov == 1.0:
		w.buf.WriteByte(byte(ShredConstFull))
		w.writeStringTable([]string{k, pairs[0].val})
	case distinct == 1:
		w.writeShredConstMask(k, pairs, n)
	case cov >= 0.1 && distinct <= 254:
		w.writeShredDenseDict(k, pairs, n)
	default:
		w.writeShredSparseCOO(k, pairs)
	}
}

func countDistinctVals(pairs []kvRow) int {
	distinct := make(map[string]struct{}, len(pairs))
	for _, p := range pairs {
		distinct[p.val] = struct{}{}
	}
	return len(distinct)
}

func (w *wireWriter) writeShredConstMask(k string, pairs []kvRow, n int) {
	w.buf.WriteByte(byte(ShredConstMask))
	w.writeStringTable([]string{k, pairs[0].val})
	present := make([]bool, n)
	for _, p := range pairs {
		present[p.row] = true
	}
	w.writeBitmask(present)
}

func (w *wireWriter) writeShredDenseDict(k string, pairs []kvRow, n int) {
	w.buf.WriteByte(byte(ShredDenseDict))
	w.writeStringTable([]string{k})
	dense := make([]any, n)
	for _, p := range pairs {
		dense[p.row] = p.val
	}
	w.writeDict(dense)
}

func (w *wireWriter) writeShredSparseCOO(k string, pairs []kvRow) {
	w.buf.WriteByte(byte(ShredSparseCOO))
	w.writeStringTable([]string{k})
	_ = binary.Write(&w.buf, binary.LittleEndian, uint32(len(pairs)))
	rows := make([]uint32, len(pairs))
	vals := make([]any, len(pairs))
	for i, p := range pairs {
		rows[i] = uint32(p.row)
		vals[i] = p.val
	}
	w.writeRowIDs(rows)
	w.writeDict(vals)
}

func (w *wireWriter) writeRowIDs(rows []uint32) {
	if w.rowIDBytes == 2 {
		for _, r := range rows {
			_ = binary.Write(&w.buf, binary.LittleEndian, uint16(r))
		}
		return
	}
	for _, r := range rows {
		_ = binary.Write(&w.buf, binary.LittleEndian, r)
	}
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
