# Runbook: Adopting `qpp` in an Existing Protobuf / AIP Service

## Goal

Take an existing protobuf resource (for example, an AIP-compliant service with a `List<Resources>` API) from schema discovery to a fail-closed, CI-gated `qpp` projection—classified strictly by **observed access patterns** and **measured data cardinality**, and deployed in the right serving topology (partitioned cache, streaming base+delta resolver, reference catalog, or portable CLI).

At the end of this runbook you will have:
1. A compiled protobuf `FileDescriptorSet` (`.pb`).
2. A curated `manifest.json` where every field is explicitly classified (`IGNORED` by default, active only where real queries require it).
3. A passing `qpp validate` CI gate that blocks unclassified schema drift.
4. Generated Go and/or Python projection code ready for parity testing against your existing store.

## Preconditions

Complete every check before Step 1.

1. **Go `1.24+`:** Required to run `qpp` commands (`init`, `validate`, `gen`).
   ```bash
   go version
   ```
   **Expected output:** `go version go1.24` or newer.

2. **Protobuf compiler (`protoc`):** Required to compile your `.proto` schema into a self-contained `FileDescriptorSet` (`.pb`).
   ```bash
   protoc --version
   ```
   **Expected output:** `libprotoc <version>` (e.g., `libprotoc 36.2`).

3. **Representative JSON sample of your resource** (for measuring real data cardinality in Step 3; substitute `examples/telemetry/out/telemetry_10000.json` if practicing on the repo demo):
   ```bash
   ls -lh examples/telemetry/telemetry.proto examples/telemetry/manifest.json
   ```
   **Expected output:** Both files exist with non-zero size and exit code `0`.

4. **Python `3.11+`:** Used in Step 3 for the one-line cardinality audit.
   ```bash
   python3 --version
   ```
   **Expected output:** `Python 3.11` or newer.

---

## Before You Start: Choose the Right Topology

Do **not** drop `qpp` directly in front of a global, strongly-consistent, high-churn `List<Resources>` table (`100M+` rows with read-your-writes guarantees). Pick the topology that matches your workload:

| Workload | Recommended Topology | Notes |
| :--- | :--- | :--- |
| **Partitioned / scoped working sets** (per-trial, per-batch, per-tenant, `1K–500K` rows) | **Partitioned Snapshot Cache** (1 `.qpp` blob per partition key in Redis / GCS / pod LRU) | Invalidation is per-partition; eliminates multi-dimensional DB secondary indexes. |
| **Streaming cached calculations / slot resolution** (events arrive over time, triggers intersect across dimensions) | **Base `.qpp` Snapshot + Hot Delta Slot Buffer** *(LSM pattern)* | Base `.qpp` holds 99% of cohort history at `~46 B/rec`; tiny mutable KV delta absorbs single-slot fills in `O(1)` until next compaction. *(If you only ever do single-key slot lookups `(cohort, entity, metric) -> val`, use a plain KV/Redis Hash instead of `qpp`.)* |
| **Slowly changing reference catalogs** (rules, ontologies, calculation definitions, device registries) | **Immutable `.qpp` in pod RAM** (hot-swapped via `atomic.Pointer`) | Zero DB/RPC dependency on the hot path. |
| **Local triage, CLIs, edge/WASM, LLM agent working memory** | **Standalone `.qpp` artifact** | Zero `.proto`, zero DB, zero credentials; `~36×` smaller than JSON. |
| **Global unbounded OLTP table** (`100M+` rows, read-your-writes) | **Do not use `qpp`** → use Spanner / Postgres | — |
| **Ad-hoc SQL joins / `1B+` historical rows** | **Do not use `qpp`** → use Parquet + DuckDB / BigQuery | — |

---

## Steps

### Step 1: Inventory Access Patterns Using AIP `List` as Your Proxy

**Why:** Even when `qpp` runs inside a partitioned cache or streaming resolver rather than directly behind a global `List` RPC, your AIP-132 / AIP-160 `List<Resources>` contract is the clearest inventory of real predicates. **Access patterns—never the `.proto` file—drive which fields are active.**

Collect real `List` `filter` strings from request logs, traces, API docs, or downstream resolver callers and list every unique `(field_path, operator)` pair:

```text
Example inventory extracted from List filters:
  event_id                 -> primary key back-pointer (hydrates full record / joins slots)
  entity.source            -> =
  entity.id                -> =
  batch_group              -> =
  group_instance           -> =
  recorded_at              -> >= , <
  deleted                  -> presence check (exclude deleted by default)
  annotations              -> map key presence (:), map.key = val
  readings.metric_code     -> =
  readings.numeric.value   -> >= , <=
  readings.categorical.label -> =
  readings.text.note       -> : (substring)
```

**Verify:** Confirm every field on your list maps to at least one real query today. Leave every other field out of this list—it will remain `IGNORED` (`0 B`).

---

### Step 2: Measure Data Cardinality on a Representative Sample

**Why:** Two string fields that both use `=` can need completely different strategies depending on distinct-value count. Putting a high-cardinality unique string (such as `trace_id` or `correlation_id`) into `BOUNDED` explodes the dictionary to `O(N)` and defeats compaction.

Run a quick distinct-value count over a representative JSON sample (replace the path and field names with your own corpus):

```bash
python3 -c '
import json
data = json.load(open("examples/telemetry/out/telemetry_10000.json"))["events"]
print("total_rows:", len(data))
for key in ["batchGroup", "groupInstance", "locale", "traceId"]:
    vals = {r.get(key) for r in data if r.get(key) is not None}
    print(f"  {key:16s} distinct={len(vals)}")
'
```

**Expected output:**
```text
total_rows: 10000
  batchGroup       distinct=4
  groupInstance    distinct=600
  locale           distinct=1
  traceId          distinct=10000
```

**Verify:** Confirm you know the distinct count for every candidate string/ID field from Step 1:
- Low (`< 256`) → `ENUM`
- Bounded (`256 – ~65K`) → `BOUNDED`
- High / `O(N)` with fixed grammar (e.g., `G<20b>-I<12b>`) → `BIJECTIVE`
- Unique 128-bit PK → `UUID`
- High / `O(N)` with no filter need (`traceId`) → `IGNORED`

Stop and reconsider any `BOUNDED` candidate whose distinct count approaches `total_rows`.

---

### Step 3: Compile Your Protobuf `FileDescriptorSet` (`.pb`)

**Why:** `qpp` inspects a self-contained binary descriptor set at build time so no `.proto` parser or protobuf runtime is needed at query time.

```bash
protoc --include_imports \
  --descriptor_set_out=examples/telemetry/telemetry.pb \
  -I examples/telemetry examples/telemetry/telemetry.proto
```

*(Replace `examples/telemetry/...` with your service's `-I` proto root and `.proto` file.)*

**Verify:** Confirm the `.pb` file was created and is non-empty:

```bash
ls -lh examples/telemetry/telemetry.pb
```

**Expected output:**
```text
-rw-r--r-- ... 2.3K ... examples/telemetry/telemetry.pb
```

---

### Step 4: Scaffold a Fail-Closed Manifest (`qpp init`)

**Why:** `qpp init` walks every reachable field in your root message and writes a valid manifest with **every field set to `IGNORED`**, alongside strategy hints.

```bash
go run ./cmd/qpp init \
  --descriptor examples/telemetry/telemetry.pb \
  --root TelemetryEvent \
  --profile telemetry_demo \
  --out /tmp/my_service_manifest.json
```

**Expected output:**
```text
Wrote fail-closed scaffold (41 fields, all IGNORED) to /tmp/my_service_manifest.json

Discovered Fields & Suggested Strategies (flip only the fields your access patterns need):
  ...
```

**Verify:** Confirm exit code `0` and that the scaffold file exists at `/tmp/my_service_manifest.json`.

---

### Step 5: Classify Only Active Fields in `manifest.json`

**Why:** Each active field costs bytes per row; each `IGNORED` field costs `0 B` and fails closed if queried by mistake.

Edit your manifest using the Step 1 access-pattern list and Step 2 cardinality measurements:

| Access Pattern + Cardinality | `strategy` | Required / Key Options | Byte Cost / Row | Cardinality / Validator Rules |
| :--- | :--- | :--- | :--- | :--- |
| Primary key back-pointer (`=`) | `UUID` | — | `16 B` + `O(1)` index | 128-bit UUID; zero dictionary overhead. |
| Sub-message presence only (e.g., `deleted`) | `ENUM` | `"mode": "presence_bit"` | `1 bit` (`0.125 B`) | Only valid leaf strategy on a non-well-known message. |
| Equality (`=`, `IN`), `< 256` distinct values | `ENUM` | — | `1 B` (`u8` dict) | Ideal for status, source, region. |
| Equality (`=`, `IN`), bounded vocab (`~256–65K`) | `BOUNDED` | `"required": true` if repeated branch key | `1–4 B` adaptive dict | **Avoid** on unique `O(N)` strings (`trace_id`, URLs). |
| Equality (`=`, `IN`), high-cardinality fixed grammar | `BIJECTIVE` | `"codec": "code_pair_u32"` | `4 B` (`u32`) | Zero dictionary; codec must be registered in `BijectiveRegistry`. |
| Prefix fully derivable from a `BIJECTIVE` field | `DERIVED` | `"derived_from": "<parent>"` | **`0 B`** | Optional `"validate_derived_json"` on parent verifies consistency at encode time. |
| Range (`<`, `<=`, `>`, `>=`) on timestamp | `TIMESTAMP` | — | `8 B` (`int64` µs) | For `google.protobuf.Timestamp` fields. |
| Map key presence (`map:"k"`) or `map.k = "v"` | `SHREDDED_MAP` | — | Adaptive per-key | Maps **must** be `SHREDDED_MAP` or `IGNORED`. Avoid unbounded random map keys. |
| Numeric range (`<`, `<=`, `>`, `>=`) | `NUMERIC` | `"precision": "f32"` (or `"f64"`) | `4 B` / `8 B` | Set `"required": true` on repeated child numeric branches. |
| Short free-text substring (`:`) | `TEXT_RESIDUAL` | `"required": true` if repeated branch | Raw UTF-8 + offsets | Pass 2 scan; keep to short notes, never multi-KB blobs. |
| Not in any Step 1 query | **`IGNORED`** | — | **`0 B`** | Queries referencing this field fail closed with an error. |

**Verify:** Confirm every field you promoted from `IGNORED` appears in your Step 1 access-pattern list.

---

### Step 6: Validate Fail-Closed Schema Coverage (`qpp validate`)

**Why:** Verifies that **zero** protobuf fields are unclassified, **zero** manifest paths are stale/misspelled, and every strategy matches its protobuf type.

```bash
go run ./cmd/qpp validate \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json
```

**Expected output:**
```text
OK: profile=telemetry_demo root=TelemetryEvent visited=46 active_cols=12 derived=1 ignored=28
```

**Verify:** Confirm exit code `0` and check `active_cols`, `derived`, and `ignored` match your manifest counts. Stop if any error is printed.

---

### Step 7: Generate Typed Go Projection Code (`qpp gen`)

**Why:** Produces a typed Go library (`Load`, `Search`, `SearchAIP160`), a thin Cobra CLI, and an operator `RUNBOOK.md` tailored to your schema.

```bash
go run ./cmd/qpp gen \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json \
  --lang go --out examples/telemetry/generated \
  --pkg telemetryqpp --cli telemetry-qpp --json-key events \
  --import-path github.com/stephen-mcelhose/queryable-protobuf-projections/examples/telemetry/generated/telemetryqpp
```

**Expected output:**
```text
Generated Go library (examples/telemetry/generated/telemetryqpp/projection.go), Cobra CLI (examples/telemetry/generated/cmd/telemetry-qpp/main.go), and RUNBOOK.md under examples/telemetry/generated
```

**Verify:** Confirm exit code `0` and that `projection.go` compiles with `go build ./...`.

---

### Step 8: Wire `qpp validate` as a CI Fail-Closed Gate

**Why:** Prevents silent schema drift—when someone adds, renames, or removes a `.proto` field, CI fails immediately until the manifest classifies the change.

Add this step to your CI workflow (e.g., `.github/workflows/ci.yml`):

```yaml
- name: Validate QPP manifest against protobuf descriptor (fail-closed)
  run: |
    protoc --include_imports \
      --descriptor_set_out=/tmp/schema.pb \
      -I proto proto/my_resource.proto
    go run ./cmd/qpp validate \
      --descriptor /tmp/schema.pb \
      --manifest projections/my_resource.manifest.json
```

**Verify:** Simulate schema drift locally by temporarily deleting one key from a copy of `manifest.json` and running `qpp validate`:
- **Expected signal:** Non-zero exit (`1`) printing `fail-closed violation: 1 proto field(s) lack an explicit ADR-0003 EncodingStrategy: [<field>]`.
- **Developer workflow when CI fails on a new field:**
  1. Not needed by any filter (default) → add `"<field>": { "strategy": "IGNORED" }` (`0 B`), re-run `qpp validate`.
  2. Needed by a filter → classify using Step 5, re-run `qpp gen`, commit updated manifest + generated code.

---

### Step 9: Verify Bit-Exact Parity Before Cutover

**Why:** Before routing a cache or streaming resolver to `qpp`, replay real Step 1 AIP-160 filters against both your existing store and your `.qpp` projection to confirm identical ordered primary-key results.

See `examples/grpc-service/RUNBOOK.md` for a runnable dual-mode (`qpp` vs. relational SQLite) parity harness and `examples/grpc-service/parity_test.go` for table-driven parity assertions (`parity_exact=true`).

**Verify:** Confirm `parity_exact=true` across every access pattern in your Step 1 inventory before enabling `qpp` reads in production.

---

## Troubleshooting

| Symptom / Error Signal | Cause | Recovery Command |
| :--- | :--- | :--- |
| `fail-closed violation: N proto field(s) lack an explicit ADR-0003 EncodingStrategy: [...]` | New `.proto` field was added without classifying it in `manifest.json`. | Add each listed path to `manifest.json` (`IGNORED` by default, or an active strategy from Step 5) and re-run `qpp validate`. |
| `manifest contains unknown/unreachable proto paths: [...]` | Field was renamed or removed in `.proto`, or misspelled in `manifest.json`. | Remove or rename the stale path in `manifest.json` and re-run `qpp validate`. |
| `message field "<f>" cannot use leaf strategy <S>` | A leaf strategy (e.g., `BOUNDED`) was applied to a nested protobuf message. | Tag the message's leaf subfields (`<f>.sub`), mark `<f>` as `IGNORED`, or use `ENUM` with `"mode": "presence_bit"`. |
| `map field "<f>" must use SHREDDED_MAP or IGNORED` | A protobuf `map<k,v>` field was given a non-map strategy. | Change strategy to `SHREDDED_MAP` or `IGNORED` and re-run `qpp validate`. |
| `field "<f>" requires registered BIJECTIVE codec, got "<c>"` | `codec` name is missing or not registered in `BijectiveRegistry`. | Use a registered codec (e.g., `code_pair_u32`) or register your custom codec in `pkg/codecs/`. |
| `.qpp` file is unexpectedly large (`> 200 B/rec`) | A high-cardinality `O(N)` string was tagged `BOUNDED`, or a large blob was tagged `TEXT_RESIDUAL`. | Re-run Step 2 cardinality check; switch to `BIJECTIVE`, `UUID`, or `IGNORED` and re-encode. |
