# Runbook: Dual-Mode gRPC + SQLite Reference Service (`examples/grpc-service`)

## Goal

Load the 10,000-record `TelemetryEvent` corpus into two SQLite databases—a primary-key-only System of Record (`telemetry_pk.db`) and a normalized 3-table / 12-index relational baseline (`telemetry_indexed.db`)—start the `TelemetryService` gRPC server, and verify:

1. **Footprint contrast:** `465 KB` QPP projection (`46.5 B/rec`) vs `12.5 MB` relational SQLite index DB (`1,247.2 B/rec`, `26.8×` larger).
2. **Bit-exact parity & latency:** Identical ordered UUID results between `BACKEND_QPP` and `BACKEND_SQLITE` across typed access patterns.
3. **Two-tier PK hydration:** Sub-millisecond QPP search + PK-only SQLite lookup restoring all 41 fields (including the 28 `IGNORED` archival fields).

## Preconditions

Run all checks from `examples/grpc-service` before Step 1.

1. **Go `1.24+`:** Required to build and run `telemetry-grpc`.
   ```bash
   go version
   ```
   **Expected output:** `go version go1.24` or newer.

2. **Working directory:** Confirm you are inside `examples/grpc-service`.
   ```bash
   ls -d ./cmd/telemetry-grpc
   ```
   **Expected output:** `./cmd/telemetry-grpc`

3. **Generated 10,000-record corpus & QPP binary:** Complete Steps 6–7 of `examples/telemetry/RUNBOOK.md` so both artifacts exist.
   ```bash
   ls -lh ../telemetry/out/telemetry_10000.json ../telemetry/out/telemetry_10000.bin
   ```
   **Expected output:** `telemetry_10000.json` (~`16M`) and `telemetry_10000.bin` (~`454K`) with exit code `0`.

---

## Steps

### Step 1: Build the `telemetry-grpc` Binary

**Why:** Compiles the gRPC server and CLI client once so subsequent commands run without `go run` overhead.

```bash
go build -o /tmp/telemetry-grpc ./cmd/telemetry-grpc
```

**Verify:** Confirm the binary prints subcommands (`load`, `serve`, `search`, `get`, `compare`):

```bash
/tmp/telemetry-grpc --help
```

**Expected output:** Prints Cobra usage help listing `compare`, `get`, `load`, `search`, and `serve` with exit code `0`.

---

### Step 2: Load the 10,000-Record Corpus into Both SQLite Databases

**Why:** Populates `out/telemetry_pk.db` (1 PK-only table, 0 secondary indexes) and `out/telemetry_indexed.db` (3 normalized tables, 12 secondary indexes) for side-by-side comparison.

```bash
/tmp/telemetry-grpc load \
  --input ../telemetry/out/telemetry_10000.json \
  --pk-db out/telemetry_pk.db \
  --indexed-db out/telemetry_indexed.db
```

**Expected output:**
```text
Loaded N=10000 records in <duration>
  PK-only DB (System of Record, 0 secondary indexes): out/telemetry_pk.db (46923776 B, 4692.4 B/rec)
  Indexed relational DB (3 tables, 12 indexes):       out/telemetry_indexed.db (12472320 B, 1247.2 B/rec)
```

**Verify:** Confirm `N=10000` loaded and both files exist under `out/` (`ls -lh out/`). Notice `telemetry_indexed.db` (`12.5 MB`) is `26.8×` larger than `telemetry_10000.bin` (`465 KB`).

---

### Step 3: Start the `TelemetryService` gRPC Server

**Why:** Loads `telemetry_10000.bin` into memory alongside read-only handles to both SQLite databases and serves `SearchEvents`, `GetEvent`, and `CompareBackends`.

Run in a dedicated terminal (or background with `&` and stop with `kill` when finished):

```bash
/tmp/telemetry-grpc serve \
  --bin ../telemetry/out/telemetry_10000.bin \
  --pk-db out/telemetry_pk.db \
  --indexed-db out/telemetry_indexed.db \
  --addr 127.0.0.1:50051
```

**Expected output:**
```text
TelemetryService gRPC listening on 127.0.0.1:50051 (qpp=../telemetry/out/telemetry_10000.bin, pk_db=out/telemetry_pk.db, indexed_db=out/telemetry_indexed.db)
```

**Verify:** Confirm the listening line appears with no error before running Step 4 in a second terminal.

---

### Step 4: Compare QPP vs SQLite on Embedded Entity (`ENUM` + `BOUNDED`)

**Why:** Verifies bit-exact parity and measures latency for a selective point-like entity lookup.

```bash
/tmp/telemetry-grpc compare --addr 127.0.0.1:50051 --entity-source RACK --entity-id S-0042
```

**Expected output:**
```text
parity_exact=true filter_ratio=<N>x (key resolution only; excludes PK hydration)
  QPP:    matched=1 latency=<us> us sample=[e51eaf99-dded-4581-8ed0-24869a7a3c8d]
  SQLite: matched=1 latency=<us> us sample=[e51eaf99-dded-4581-8ed0-24869a7a3c8d]
```

**Verify:** Confirm `parity_exact=true` and `matched=1` on both backends.

---

### Step 5: Compare QPP vs SQLite on Annotations (`SHREDDED_MAP` Key + Key=Value)

**Why:** Contrasts QPP's shredded map columns against relational `EXISTS` subqueries over `telemetry_annotations`.

```bash
/tmp/telemetry-grpc compare --addr 127.0.0.1:50051 --annotations-key tier --annotations env=prod
```

**Expected output:**
```text
parity_exact=true filter_ratio=<N>x (key resolution only; excludes PK hydration)
  QPP:    matched=77 latency=<us> us sample=[0c70d59b-b57a-4561-809f-be12f71cd694 6b1fc6d6-2d6b-46c4-8f07-19648dbbeed1 cf9a3bf7-71a0-4794-80b7-370aa597123a]
  SQLite: matched=77 latency=<us> us sample=[0c70d59b-b57a-4561-809f-be12f71cd694 6b1fc6d6-2d6b-46c4-8f07-19648dbbeed1 cf9a3bf7-71a0-4794-80b7-370aa597123a]
```

**Verify:** Confirm `parity_exact=true` and `matched=77` on both backends.

---

### Step 6: Compare QPP vs SQLite on Repeated Child Numeric Range (`NUMERIC` `f32`)

**Why:** Contrasts QPP's columnar child table scan against relational `EXISTS` filtering on `telemetry_readings`.

```bash
/tmp/telemetry-grpc compare --addr 127.0.0.1:50051 --readings-metric-code TEMP_C --readings-numeric-value-min 80.0
```

**Expected output:**
```text
parity_exact=true filter_ratio=<N>x (key resolution only; excludes PK hydration)
  QPP:    matched=1105 latency=<us> us sample=[0abf105b-01b4-4dce-88b6-3f275e7029e1 c9f9694e-ea35-4761-856b-44bf3a5379ea 51dfc8e6-a86c-4d43-80ea-5c6933f839df]
  SQLite: matched=1105 latency=<us> us sample=[0abf105b-01b4-4dce-88b6-3f275e7029e1 c9f9694e-ea35-4761-856b-44bf3a5379ea 51dfc8e6-a86c-4d43-80ea-5c6933f839df]
```

**Verify:** Confirm `parity_exact=true` and `matched=1105` on both backends.

---

### Step 7: Compare QPP vs SQLite on a Compound Multi-Strategy Filter

**Why:** Verifies parity across `ENUM` (`entity.source`), `SHREDDED_MAP` (`annotations.env`), `TEXT_RESIDUAL` (`readings.text.note`), and soft-delete exclusion (`deleted = false`).

```bash
/tmp/telemetry-grpc compare --addr 127.0.0.1:50051 \
  --entity-source RACK --annotations env=prod --readings-text-note-contains spike
```

**Expected output:**
```text
parity_exact=true filter_ratio=<N>x (key resolution only; excludes PK hydration)
  QPP:    matched=9 latency=<us> us sample=[6ca80cb7-f1d6-42b2-8721-a9612d0db025 6659ff74-0559-4b22-8cf0-60ac01a3cc71 153ccb37-10ba-4274-84e8-e4fd382e0ec5]
  SQLite: matched=9 latency=<us> us sample=[6ca80cb7-f1d6-42b2-8721-a9612d0db025 6659ff74-0559-4b22-8cf0-60ac01a3cc71 153ccb37-10ba-4274-84e8-e4fd382e0ec5]
```

**Verify:** Confirm `parity_exact=true` and `matched=9` on both backends.

---

### Step 8: Search via QPP and Hydrate Full 41-Field Records from the PK DB

**Why:** Demonstrates the two-tier production serving pattern: QPP finds the UUIDs without secondary DB indexes, then SQLite hydrates the full lossless record by primary key.

```bash
/tmp/telemetry-grpc search --addr 127.0.0.1:50051 \
  --backend qpp --view full --entity-source RACK --entity-id S-0042
```

**Expected output:**
```text
backend=BACKEND_QPP matched=1 returned=1 search=<us> us hydrate=<us> us
  e51eaf99-dded-4581-8ed0-24869a7a3c8d (hydrated 1694 B)
```

**Verify:** Confirm `backend=BACKEND_QPP`, `matched=1`, and `hydrated 1694 B`.

---

### Step 9: Fetch a Single Lossless Record via `GetEvent` RPC

**Why:** Confirms direct primary-key hydration returns `IGNORED` archival fields (`checksumSha256`, `complianceTag`, `locale`) that were omitted from the QPP projection.

```bash
/tmp/telemetry-grpc get --addr 127.0.0.1:50051 --event-id e51eaf99-dded-4581-8ed0-24869a7a3c8d
```

**Expected output:**
```text
event_id=e51eaf99-dded-4581-8ed0-24869a7a3c8d bytes=1694
{"annotations":{"env":"prod","region":"us-east-1"},"batchGroup":"RUN-2026-W10","checksumSha256":...}
```

**Verify:** Confirm exit code `0`, `bytes=1694`, and the JSON payload includes archival fields such as `checksumSha256` and `locale`.

---

## Troubleshooting

| Symptom / Error Signal | Cause | Recovery Command |
| :--- | :--- | :--- |
| `open ../telemetry/out/telemetry_10000.json: no such file or directory` | Synthetic corpus has not been generated yet. | From repo root, run Steps 6–7 of `examples/telemetry/RUNBOOK.md`. |
| `connection refused` on `search` / `compare` / `get` | gRPC server from Step 3 is not running or bound to a different `--addr`. | Start `/tmp/telemetry-grpc serve` (Step 3) and match `--addr`. |
| `bind: address already in use` | Another process is already listening on `127.0.0.1:50051`. | Pass `--addr 127.0.0.1:50052` to `serve` and client commands, or stop the existing process. |
| `ping pk db ... unable to open database file` | Step 2 (`load`) was skipped or wrote to a different path. | Re-run Step 2 to generate `out/telemetry_pk.db` and `out/telemetry_indexed.db`. |
