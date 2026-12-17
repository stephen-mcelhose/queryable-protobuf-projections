# End-to-End Walkthrough Runbook: `examples/telemetry`

**Goal:** Walk from a rich 41-field `.proto` schema (`TelemetryEvent`) to a compiled `46.5 B/rec` binary projection (`36.7×` smaller than minified JSON) and generated Go + Python query tools—exercising **every `qpp` encoding strategy**.

## Preconditions

- Go `1.24+` (`go version`)
- `protoc` (`protoc --version`)
- *(Optional, for Python parity)* Python `3.11+` with `numpy` and `protobuf`

---

## Step 1: Identify & Compile the Protoset (`.pb`)

Inspect `examples/telemetry/telemetry.proto` (41 leaf fields across an embedded `Entity`, grouping keys, timestamps, `annotations` map, repeated `readings`, and 28 archival/audit/UI fields), then compile its self-contained `FileDescriptorSet`:

```bash
protoc --include_imports \
  --descriptor_set_out=examples/telemetry/telemetry.pb \
  -I examples/telemetry examples/telemetry/telemetry.proto
```

**Verify:** `examples/telemetry/telemetry.pb` exists (`~5 KB`).

---

## Step 2: Scaffold & Mark Projection Strategies (`qpp init`)

Run `qpp init` to walk every field in `telemetry.pb` and print strategy suggestions (all fields start as `IGNORED` so you only pay bytes for real access patterns):

```bash
go run ./cmd/qpp init \
  --descriptor examples/telemetry/telemetry.pb \
  --root TelemetryEvent \
  --profile telemetry_demo \
  --out /tmp/telemetry_scaffold.json
```

Compare your scaffold against the curated `examples/telemetry/manifest.json` (`12` active columns + `1` `DERIVED` + `28` `IGNORED`), then validate fail-closed coverage:

```bash
go run ./cmd/qpp validate \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json
```

**Expected Output:**
```text
OK: profile=telemetry_demo root=TelemetryEvent visited=46 active_cols=12 derived=1 ignored=28
```

---

## Step 3: Generate Protoset-Specific Go & Python Tools (`qpp gen`)

```bash
# Go library package + thin Cobra CLI + RUNBOOK.md
go run ./cmd/qpp gen \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json \
  --lang go --out examples/telemetry/generated \
  --pkg telemetryqpp --cli telemetry-qpp --json-key events \
  --import-path github.com/stephen-mcelhose/queryable-protobuf-projections/examples/telemetry/generated/telemetryqpp

# Python library module + thin stdlib argparse CLI
go run ./cmd/qpp gen \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json \
  --lang python --out examples/telemetry/generated --pkg telemetry_qpp
```

---

## Step 4: Generate `N = 10,000` Synthetic Records & Encode

```bash
go run ./examples/telemetry/gen_data -n 10000 -out examples/telemetry/out/telemetry_10000.json

go run ./examples/telemetry/generated/cmd/telemetry-qpp encode \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json \
  --input examples/telemetry/out/telemetry_10000.json \
  --out examples/telemetry/out/telemetry_10000.bin
```

**Expected Output:**
```text
Generated N=10000 synthetic TelemetryEvent records -> examples/telemetry/out/telemetry_10000.json (17090613 B, 1709.1 B/rec)
Encoded N=10000 profile=telemetry_demo bytes=465390 (46.5 B/rec) in ~41 ms
```

---

## Step 5: Query Every Encoding Strategy (Go & Python)

Build the generated Go binary once for instant microsecond runs:

```bash
go build -o /tmp/telemetry-qpp ./examples/telemetry/generated/cmd/telemetry-qpp
BIN=examples/telemetry/out/telemetry_10000.bin
```

1. **Embedded `Entity` (`ENUM` + `BOUNDED`):**
   ```bash
   /tmp/telemetry-qpp search --bin "$BIN" --entity-source RACK --entity-id S-0042
   ```
   *(Expected: `1 / 10000` row — `e51eaf99-dded-4581-8ed0-24869a7a3c8d`)*

2. **Primary Key Point Lookup (`UUID`, `O(1)` `UUIDIndex`):**
   ```bash
   /tmp/telemetry-qpp search --bin "$BIN" --event-id e51eaf99-dded-4581-8ed0-24869a7a3c8d
   ```

3. **Grouping Factor (`BOUNDED`):**
   ```bash
   /tmp/telemetry-qpp search --bin "$BIN" --batch-group RUN-2026-W10 --limit 3
   ```

4. **Bijective Packed Pair (`BIJECTIVE` `code_pair_u32`, `0 B` `DERIVED` `group_class`):**
   ```bash
   /tmp/telemetry-qpp search --bin "$BIN" --filter 'group_instance = "4116483"' --limit 3
   ```

5. **Time Window (`TIMESTAMP`):**
   ```bash
   /tmp/telemetry-qpp search --bin "$BIN" --recorded-at-after 2026-03-05T00:00:00Z --recorded-at-before 2026-03-06T00:00:00Z --limit 3
   ```

6. **Soft-Delete Presence Bit (`ENUM` `mode=presence_bit`):**
   ```bash
   /tmp/telemetry-qpp search --bin "$BIN" --include-deleted --batch-group RUN-2026-W10 --limit 3
   ```

7. **Annotations by Key Presence AND Key=Value (`SHREDDED_MAP`):**
   ```bash
   /tmp/telemetry-qpp search --bin "$BIN" --annotations-key tier --annotations env=prod --limit 3
   ```
   *(Expected: `77 / 10000` rows in `~50 µs`)*

8. **Repeated Child Numeric Range (`NUMERIC` `f32`):**
   ```bash
   /tmp/telemetry-qpp search --bin "$BIN" --readings-metric-code TEMP_C --readings-numeric-value-min 80.0 --limit 3
   ```

9. **Repeated Child Categorical (`BOUNDED`):**
   ```bash
   /tmp/telemetry-qpp search --bin "$BIN" --readings-categorical-label CRIT --limit 3
   ```

10. **Short Text Substring Search (`TEXT_RESIDUAL`):**
    ```bash
    /tmp/telemetry-qpp search --bin "$BIN" --readings-text-note-contains spike --limit 3
    ```
    *(Expected: `89 / 10000` rows in `~66 µs`)*

11. **Compound AIP-160 Filter (Go & Python Bit-Exact Parity):**
    ```bash
    /tmp/telemetry-qpp search --bin "$BIN" \
      --filter 'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"'

    PYTHONPATH=python/qpp:examples/telemetry/generated/python \
      python3 examples/telemetry/generated/python/telemetry_qpp_cli.py --bin "$BIN" \
      --filter 'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"'
    ```
    *(Expected in both Go and Python: `11 / 10000` rows)*

12. **Fail-Closed Rejection of an `IGNORED` Field:**
    ```bash
    /tmp/telemetry-qpp search --bin "$BIN" --filter 'locale = "en-US"'
    ```
    *(Expected: non-zero exit — `field "locale" is not present in projection profile "telemetry_demo" (ignored or unknown)`)*
