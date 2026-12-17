# Runbook: End-to-End Walkthrough (`examples/telemetry`)

## Goal

Compile a 41-field protobuf schema (`TelemetryEvent`) into a `46.5 B/rec` binary projection (`36.7×` smaller than minified JSON), generate typed Go and Python query tools, and verify every `qpp` encoding strategy—including Go/Python bit-exact parity and fail-closed rejection of `IGNORED` fields.

## Preconditions

Run all checks from the repository root (`queryable-protobuf-projections`) before Step 1.

1. **Go `1.24+`:** Required to run `qpp` commands and build the generated Go CLI.
   ```bash
   go version
   ```
   **Expected output:** `go version go1.24` or newer (e.g., `go version go1.27.3 darwin/arm64`).

2. **Protobuf compiler (`protoc`):** Required to compile `telemetry.proto` into a `FileDescriptorSet` (`.pb`).
   ```bash
   protoc --version
   ```
   **Expected output:** `libprotoc <version>` (e.g., `libprotoc 36.2`).

3. **Python `3.11+` with `numpy` and `protobuf`** *(required for Step 20 Python parity check)*:
   ```bash
   python3 -c "import numpy, google.protobuf; print('numpy:', numpy.__version__, 'protobuf:', google.protobuf.__version__)"
   ```
   **Expected output:** `numpy: <version> protobuf: <version>` with exit code `0`.

---

## Steps

### Step 1: Compile the Protoset (`.pb`)

**Why:** `qpp` compiles projections from a self-contained protobuf `FileDescriptorSet` so no `.proto` parser or protobuf runtime is needed at query time.

```bash
protoc --include_imports \
  --descriptor_set_out=examples/telemetry/telemetry.pb \
  -I examples/telemetry examples/telemetry/telemetry.proto
```

**Verify:** Confirm `examples/telemetry/telemetry.pb` was created (~`2.3 KB`):

```bash
ls -lh examples/telemetry/telemetry.pb
```

**Expected output:**
```text
-rw-r--r-- ... 2.3K ... examples/telemetry/telemetry.pb
```

---

### Step 2: Scaffold a Fail-Closed Manifest (`qpp init`)

**Why:** `qpp init` discovers every leaf field in `telemetry.pb`, marks all fields `IGNORED` by default, and suggests strategies so you only pay bytes for real access patterns.

```bash
go run ./cmd/qpp init \
  --descriptor examples/telemetry/telemetry.pb \
  --root TelemetryEvent \
  --profile telemetry_demo \
  --out /tmp/telemetry_scaffold.json
```

**Expected output:**
```text
Wrote fail-closed scaffold (41 fields, all IGNORED) to /tmp/telemetry_scaffold.json

Discovered Fields & Suggested Strategies (flip only the fields your access patterns need):
  annotations                            -> SHREDDED_MAP               (protobuf map<k,v> (query by key or key=value))
  ...
```

**Verify:** Confirm `/tmp/telemetry_scaffold.json` exists and reports `41 fields, all IGNORED`.

---

### Step 3: Validate the Curated Manifest (`qpp validate`)

**Why:** Ensures fail-closed schema coverage—every protobuf field in `telemetry.pb` must be explicitly classified in `examples/telemetry/manifest.json` (`12` active + `1` `DERIVED` + `28` `IGNORED`).

```bash
go run ./cmd/qpp validate \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json
```

**Expected output:**
```text
OK: profile=telemetry_demo root=TelemetryEvent visited=46 active_cols=12 derived=1 ignored=28
```

**Verify:** Confirm exit code `0` and `active_cols=12 derived=1 ignored=28`. Stop if any field is reported unclassified.

---

### Step 4: Generate the Go Library, Cobra CLI, and Operator Runbook (`qpp gen --lang go`)

**Why:** Generates a schema-specific Go library, typed Cobra CLI (`telemetry-qpp`), and `examples/telemetry/generated/RUNBOOK.md`.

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

**Verify:** Confirm exit code `0` and all three generated artifacts are reported.

---

### Step 5: Generate the Python Library and `argparse` CLI (`qpp gen --lang python`)

**Why:** Generates a wire-compatible Python projection module and stdlib `argparse` CLI for cross-language parity.

```bash
go run ./cmd/qpp gen \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json \
  --lang python --out examples/telemetry/generated --pkg telemetry_qpp
```

**Expected output:**
```text
Generated Python library (examples/telemetry/generated/python/telemetry_qpp_projection.py) and stdlib argparse CLI (examples/telemetry/generated/python/telemetry_qpp_cli.py)
```

**Verify:** Confirm exit code `0` and both Python files are reported.

---

### Step 6: Generate `N = 10,000` Synthetic `TelemetryEvent` Records

**Why:** Produces a deterministic 10,000-record JSON corpus (`17.1 MB`) covering all 41 fields and every query strategy.

```bash
go run ./examples/telemetry/gen_data -n 10000 -out examples/telemetry/out/telemetry_10000.json
```

**Expected output:**
```text
Generated N=10000 synthetic TelemetryEvent records -> examples/telemetry/out/telemetry_10000.json (17090613 B, 1709.1 B/rec)
```

**Verify:** Confirm exact size `17090613 B` (`1709.1 B/rec`).

---

### Step 7: Encode the JSON Corpus into a QPP Binary Projection

**Why:** Compacts the `17.1 MB` JSON corpus into a self-describing `465 KB` binary projection (`QPP\x00\x00\x00\x00\x01`).

```bash
go run ./examples/telemetry/generated/cmd/telemetry-qpp encode \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json \
  --input examples/telemetry/out/telemetry_10000.json \
  --out examples/telemetry/out/telemetry_10000.bin
```

**Expected output:**
```text
Encoded N=10000 profile=telemetry_demo bytes=465390 (46.5 B/rec) in <ms> ms
```

**Verify:** Confirm exact byte count `bytes=465390 (46.5 B/rec)`.

---

### Step 8: Build the Generated Go CLI Binary

**Why:** Compiling once avoids `go run` compilation overhead so each query executes in microseconds.

```bash
go build -o /tmp/telemetry-qpp ./examples/telemetry/generated/cmd/telemetry-qpp
```

**Verify:** Confirm `/tmp/telemetry-qpp` is executable and responds to `--help`:

```bash
/tmp/telemetry-qpp --help
```

**Expected output:** Prints Cobra usage help listing `encode` and `search` subcommands with exit code `0`.

---

### Step 9: Query Embedded `Entity` (`ENUM` + `BOUNDED`)

**Why:** Verifies dictionary-coded `BOUNDED` string lookup combined with an `ENUM` column on an embedded message.

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --entity-source RACK --entity-id S-0042
```

**Expected output:**
```text
Matched 1 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  e51eaf99-dded-4581-8ed0-24869a7a3c8d
```

**Verify:** Confirm exactly `1 / 10000` row matched with UUID `e51eaf99-dded-4581-8ed0-24869a7a3c8d`.

---

### Step 10: Query Primary Key Point Lookup (`UUID`, `O(1)` `UUIDIndex`)

**Why:** Verifies `O(1)` primary-key lookup using the 16-byte `UUID` column index.

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --event-id e51eaf99-dded-4581-8ed0-24869a7a3c8d
```

**Expected output:**
```text
Matched 1 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  e51eaf99-dded-4581-8ed0-24869a7a3c8d
```

**Verify:** Confirm `1 / 10000` row matched and returned UUID matches the queried `--event-id`.

---

### Step 11: Query Grouping Factor (`BOUNDED`)

**Why:** Verifies dictionary-encoded `BOUNDED` equality filtering (excluding soft-deleted rows by default).

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --batch-group RUN-2026-W10 --limit 3
```

**Expected output:**
```text
Matched 2410 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  3a5e3429-e822-4186-884f-6f2585ae025b
  b28fb7bf-1670-4665-8f1e-6334a79786ad
  c9f6ed42-7596-4436-848f-1f109f668161
```

**Verify:** Confirm `2410 / 10000` rows matched and `3` UUIDs printed.

---

### Step 12: Query Bijective Packed Pair (`BIJECTIVE` `code_pair_u32` + `0 B` `DERIVED` `group_class`)

**Why:** Verifies bit-packed bijective codec decoding via AIP-160 `--filter`.

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --filter 'group_instance = "4116483"' --limit 3
```

**Expected output:**
```text
Matched 16 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  b12ef0d2-2224-4ea0-8c57-84b57ae9b0ee
  566f7ced-238b-4969-8bbc-067a3b9791ea
  b7024628-dc79-46ca-8096-6bab5bb9bb7a
```

**Verify:** Confirm `16 / 10000` rows matched.

---

### Step 13: Query Time Window (`TIMESTAMP`)

**Why:** Verifies inclusive lower-bound (`--recorded-at-after`) and exclusive upper-bound (`--recorded-at-before`) timestamp range filtering.

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --recorded-at-after 2026-03-05T00:00:00Z --recorded-at-before 2026-03-06T00:00:00Z --limit 3
```

**Expected output:**
```text
Matched 673 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  0f78da62-52ce-4c44-8443-c5134048b833
  cdd3a2b8-0465-4da9-89de-714342cdcda5
  901685ec-2046-430c-86fc-8f34b9359719
```

**Verify:** Confirm `673 / 10000` rows matched.

---

### Step 14: Query Soft-Delete Presence Bit (`ENUM` `mode=presence_bit`)

**Why:** Verifies `--include-deleted` surfaces the 54 soft-deleted rows in `RUN-2026-W10` that Step 11 excluded (`2410` → `2464`).

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --include-deleted --batch-group RUN-2026-W10 --limit 3
```

**Expected output:**
```text
Matched 2464 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  3a5e3429-e822-4186-884f-6f2585ae025b
  b28fb7bf-1670-4665-8f1e-6334a79786ad
  c9f6ed42-7596-4436-848f-1f109f668161
```

**Verify:** Confirm `2464 / 10000` rows matched (54 more than Step 11's `2410`).

---

### Step 15: Query Annotations by Key Presence AND Key=Value (`SHREDDED_MAP`)

**Why:** Verifies shredded `map<string, string>` filtering combining key existence (`--annotations-key`) and exact `k=v` match (`--annotations`).

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --annotations-key tier --annotations env=prod --limit 3
```

**Expected output:**
```text
Matched 77 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  0c70d59b-b57a-4561-809f-be12f71cd694
  6b1fc6d6-2d6b-46c4-8f07-19648dbbeed1
  cf9a3bf7-71a0-4794-80b7-370aa597123a
```

**Verify:** Confirm `77 / 10000` rows matched.

---

### Step 16: Query Repeated Child Numeric Range (`NUMERIC` `f32`)

**Why:** Verifies repeated child-table filtering on `readings.metric_code` (`BOUNDED`) and `readings.numeric.value` (`NUMERIC` `f32` minimum bound).

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --readings-metric-code TEMP_C --readings-numeric-value-min 80.0 --limit 3
```

**Expected output:**
```text
Matched 1105 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  0abf105b-01b4-4dce-88b6-3f275e7029e1
  c9f9694e-ea35-4761-856b-44bf3a5379ea
  51dfc8e6-a86c-4d43-80ea-5c6933f839df
```

**Verify:** Confirm `1105 / 10000` rows matched.

---

### Step 17: Query Repeated Child Categorical (`BOUNDED`)

**Why:** Verifies repeated child-table categorical dictionary filtering on `readings.categorical.label`.

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --readings-categorical-label CRIT --limit 3
```

**Expected output:**
```text
Matched 1874 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  e3ecc1ee-b940-46e1-85eb-42d83f510531
  b28fb7bf-1670-4665-8f1e-6334a79786ad
  4d6a10c1-df5b-4c40-87b1-29946f8f1333
```

**Verify:** Confirm `1874 / 10000` rows matched.

---

### Step 18: Query Short Text Substring Search (`TEXT_RESIDUAL`)

**Why:** Verifies Pass 2 substring search over `readings.text.note`.

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --readings-text-note-contains spike --limit 3
```

**Expected output:**
```text
Matched 89 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  f7f70ca4-7939-46da-800c-464c5595d140
  eb6ec7af-00dd-4e92-8fb0-3625e0776674
  700e8096-c7b2-412b-813d-c6156432ba08
```

**Verify:** Confirm `89 / 10000` rows matched.

---

### Step 19: Query Compound AIP-160 Filter in Go

**Why:** Verifies multi-strategy AIP-160 `AND` evaluation across `ENUM`, `SHREDDED_MAP`, and `TEXT_RESIDUAL` in the Go runtime.

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin \
  --filter 'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"'
```

**Expected output:**
```text
Matched 11 / 10000 rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  6ca80cb7-f1d6-42b2-8721-a9612d0db025
  781b7210-3597-49e3-8623-f3d21d8f7221
  6659ff74-0559-4b22-8cf0-60ac01a3cc71
  7c88c541-b1fb-49bf-8be6-0301dd8591c0
  153ccb37-10ba-4274-84e8-e4fd382e0ec5
  891f5dda-278b-4d3e-84cb-a5becfffd5e9
  6b3ec7c1-94c4-4d60-8e2f-41e4cd558222
  51c87071-164f-4dcc-8734-a3a004b2671f
  bff9f5aa-8c5b-4632-85b3-eb5a773bed0c
  34f17459-145a-4a56-80ab-355031d24c2b
```

**Verify:** Confirm `11 / 10000` rows matched (default `--limit 10` prints the first 10 UUIDs). Save this list to compare with Step 20.

---

### Step 20: Verify Bit-Exact Python Parity on the Same Compound AIP-160 Filter

**Why:** Confirms the Python runtime decodes the exact same `.bin` projection and returns identical rows in identical order as Go.

```bash
PYTHONPATH=python/qpp:examples/telemetry/generated/python \
  python3 examples/telemetry/generated/python/telemetry_qpp_cli.py \
  --bin examples/telemetry/out/telemetry_10000.bin \
  --filter 'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"'
```

**Expected output:**
```text
Matched 11 / 10000 rows in <us> us (profile=telemetry_demo)
  6ca80cb7-f1d6-42b2-8721-a9612d0db025
  781b7210-3597-49e3-8623-f3d21d8f7221
  6659ff74-0559-4b22-8cf0-60ac01a3cc71
  7c88c541-b1fb-49bf-8be6-0301dd8591c0
  153ccb37-10ba-4274-84e8-e4fd382e0ec5
  891f5dda-278b-4d3e-84cb-a5becfffd5e9
  6b3ec7c1-94c4-4d60-8e2f-41e4cd558222
  51c87071-164f-4dcc-8734-a3a004b2671f
  bff9f5aa-8c5b-4632-85b3-eb5a773bed0c
  34f17459-145a-4a56-80ab-355031d24c2b
```

**Verify:** Confirm `11 / 10000` rows matched and all 10 printed UUIDs match Step 19 bit-for-bit.

---

### Step 21: Verify Fail-Closed Rejection of an `IGNORED` Field

**Why:** Confirms `qpp` rejects queries against `IGNORED` fields immediately rather than silently returning 0 rows.

```bash
/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin --filter 'locale = "en-US"'
```

**Expected output:**
```text
Error: field "locale" is not present in projection profile "telemetry_demo" (ignored or unknown)
```

**Verify:** Confirm non-zero exit status (`echo $?` prints `1`) and the error message names `"locale"` and `"telemetry_demo"`.

---

## Troubleshooting

| Symptom / Error Signal | Cause | Recovery Command |
| :--- | :--- | :--- |
| `protoc: command not found` | Protobuf compiler is not installed or not on `PATH`. | Install `protoc` (e.g., `brew install protobuf`) and re-run `protoc --version`. |
| `ModuleNotFoundError: No module named 'numpy'` | Python environment lacks `numpy` or `protobuf`. | `python3 -m pip install numpy protobuf` |
| `open examples/telemetry/out/telemetry_10000.bin: no such file or directory` | Running from a subdirectory instead of the repository root, or Step 7 was skipped. | `cd` to the repository root and re-run Step 6 and Step 7. |
| `unclassified field ...` during `qpp validate` | `telemetry.proto` changed without updating `manifest.json`. | Re-run Step 2 (`qpp init`) and classify the new field in `examples/telemetry/manifest.json`. |
