# Operator Runbook: `telemetry-qpp` (`telemetry_demo`)

**Goal:** Encode and query `TelemetryEvent` records using the generated `telemetry_demo` projection (`12` active columns, `1` derived, `28` ignored).

## Preconditions

- Go 1.24+ installed (`go version`).
- Compiled `FileDescriptorSet` (`.pb`), validated `manifest.json`, and input JSON corpus.

## Step 1: Encode Records into a QPP Binary Projection

```bash
go run ./cmd/telemetry-qpp encode \
  --descriptor <schema.pb> \
  --manifest <manifest.json> \
  --input <records.json> \
  --out out/telemetry_demo.bin
```

## Step 2: Query Every Projected Strategy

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

## Step 3: Verify Fail-Closed Protection on `IGNORED` Fields

```bash
go run ./cmd/telemetry-qpp search --bin out/telemetry_demo.bin --filter 'entity.display_name = "test"'
```
**Expected:** Immediate non-zero exit stating `field "entity.display_name" is not present in projection profile "telemetry_demo" (ignored or unknown)`.
