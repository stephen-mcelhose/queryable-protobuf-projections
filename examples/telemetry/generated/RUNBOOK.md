# Operator Runbook: `telemetry-qpp` (`telemetry_demo`)

## Goal

Encode and query `TelemetryEvent` records using the generated `telemetry_demo` projection (`12` active columns, `1` derived, `28` ignored), and verify every projected strategy plus fail-closed rejection on `IGNORED` fields.

## Preconditions

Complete every check from this generated directory before Step 1.

1. **Go `1.24+`:** Required to run the generated CLI.
   ```bash
   go version
   ```
   **Expected output:** `go version go1.24` or newer.

2. **Working directory:** Confirm `./cmd/telemetry-qpp` exists in your current directory.
   ```bash
   ls -d ./cmd/telemetry-qpp
   ```
   **Expected output:** `./cmd/telemetry-qpp`

3. **Input artifacts:** Ensure your compiled `FileDescriptorSet` (`<schema.pb>`), validated `<manifest.json>`, and input JSON corpus (`<records.json>`) exist on disk.
   ```bash
   ls -lh <schema.pb> <manifest.json> <records.json>
   ```
   **Expected output:** Non-empty file sizes for all three paths with exit code `0`.

## Steps

### Step 1: Encode Records into a QPP Binary Projection

**Why:** Compiles the JSON corpus into a self-describing binary projection that requires no `.proto` or protobuf runtime at query time.

```bash
mkdir -p out
go run ./cmd/telemetry-qpp encode \
  --descriptor <schema.pb> \
  --manifest <manifest.json> \
  --input <records.json> \
  --out out/telemetry_demo.bin
```

**Expected output:**
```text
Encoded N=<rows> profile=telemetry_demo bytes=<bytes> (<B/rec> B/rec) in <ms> ms
```

**Verify:** Confirm exit code `0` and `out/telemetry_demo.bin` exists (`ls -lh out/telemetry_demo.bin`).

### Step 2: Query Every Projected Strategy

**Why:** Confirms each active column decodes and filters cleanly via its generated typed CLI flags.

- **`event_id` (`UUID`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --event-id <value>
  ```
- **`batch_group` (`BOUNDED`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --batch-group <value>
  ```
- **`group_instance` (`BIJECTIVE`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --group-instance <value>
  ```
- **`entity.source` (`ENUM`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --entity-source <value>
  ```
- **`entity.id` (`BOUNDED`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --entity-id <value>
  ```
- **`recorded_at` (`TIMESTAMP`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --recorded-at-after 2026-03-01T00:00:00Z --recorded-at-before 2026-03-08T00:00:00Z
  ```
- **`deleted` (`ENUM`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --include-deleted
  ```
- **`annotations` (`SHREDDED_MAP`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --annotations-key <key>
  ```
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --annotations <key>=<value>
  ```
- **`readings.metric_code` (`BOUNDED`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --readings-metric-code <value>
  ```
- **`readings.numeric.value` (`NUMERIC`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --readings-numeric-value-min 50.0
  ```
- **`readings.categorical.label` (`BOUNDED`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --readings-categorical-label <value>
  ```
- **`readings.text.note` (`TEXT_RESIDUAL`):**
  ```bash
  go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --readings-text-note-contains spike
  ```

**Expected output (for each query above):**
```text
Matched <matched> / <total> rows in <us> us (decode=<ms> ms, profile=telemetry_demo)
  <uuid-1>
  ...
```

**Verify:** Confirm each command exits `0` and prints `profile=telemetry_demo` with the expected match count.

### Step 3: Verify Fail-Closed Protection on `IGNORED` Fields

**Why:** Ensures queries referencing unprojected fields fail fast instead of silently returning zero matches.

```bash
go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --filter 'entity.display_name = "test"'
```

**Expected output:**
```text
Error: field "entity.display_name" is not present in projection profile "telemetry_demo" (ignored or unknown)
```

**Verify:** Confirm non-zero exit status (`echo $?` prints `1`) and the error names "entity.display_name".

## Troubleshooting

| Symptom / Error Signal | Cause | Recovery Command |
| :--- | :--- | :--- |
| `stat ./cmd/telemetry-qpp: no such file or directory` | Running outside the generated output directory. | `cd` into the directory containing `./cmd/telemetry-qpp` and re-run. |
| `open out/telemetry_demo.bin: no such file or directory` | Step 1 was skipped or wrote to a different `--out` path. | Re-run Step 1 to generate `out/telemetry_demo.bin`. |
| `field ... is not present in projection profile "telemetry_demo"` | Query referenced an `IGNORED` or misspelled proto path. | Check `manifest.json` active fields or update the manifest and re-run `qpp gen`. |
