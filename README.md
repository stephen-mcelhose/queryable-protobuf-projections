# Queryable Protobuf Projections (`qpp`)

**Contract-Preserving Compaction for Operational Protobuf Read Paths**

`qpp` compiles any protobuf `FileDescriptorSet` (`.pb`) plus a **fail-closed ADR-0003 sidecar manifest** into a **self-describing, directly queryable binary projection (`QPP\x00\x00\x00\x00\x01`)**—and generates a **typed Go library + Cobra CLI** and **Python library + stdlib `argparse` CLI** tailored specifically to your schema's declared access patterns.

- **Zero `.proto`, zero `protobuf` runtime, and zero JSON at read time** (pure stdlib Go core, zero CGO).
- **Fail-closed schema drift protection:** Every field in the protobuf descriptor must be explicitly classified (`UUID`, `BIJECTIVE`, `BOUNDED`, `ENUM`, `NUMERIC`, `TIMESTAMP`, `SHREDDED_MAP`, `TEXT_RESIDUAL`, `DERIVED`, or `IGNORED`). Adding an untagged `.proto` field fails the build.
- **Pluggable AIP-160 query frontend:** Run standard [Google AIP-160](https://google.aip.dev/160) filter strings (`AND`, `OR`, `NOT`, `-`, comparisons, shredded map `annotations:"tier"` & `annotations.env = "prod"`, child numeric ranges, and text substring `:`) with fail-fast errors on `IGNORED` fields.

---

## Where `qpp` Fits (Vision & Boundaries)

`qpp` targets the **OLTP Read-Path / Operational Serving** lane—the same access-pattern-first family as Bigtable / DynamoDB Single-Table Design, except serving **multi-dimensional filters** out of a single tiny columnar projection with zero GSI duplication:

| Lane | Primary Workload | Best Tool |
| :--- | :--- | :--- |
| **OLTP Write / System of Record** | ACID writes, durability, full lossless archive | **Spanner / Postgres** |
| **OLTP Read-Path / Operational Serving** | High-QPS, sub-millisecond (`~50–80 µs`), known API access patterns (AIP-160 / typed filters), in-process Go pods, CLIs, WASM/edge, or LLM agent working memory | **`qpp` (Queryable Protobuf Projections)** |
| **OLAP / Analytical Lakehouse** | Ad-hoc SQL, multi-table joins, BI tools, `1B+` historical rows on object storage | **Apache Parquet + DuckDB / BigQuery / Iceberg** |

The **Contract Compiler** (`FileDescriptorSet` + manifest → `CompiledPlan` + `QueryAST`/AIP-160) is cleanly decoupled from the **Storage Backend**, so workloads can emit `.qpp` for microsecond operational serving or target Parquet/Arrow when crossing into OLAP.

---

## 5-Step Developer Workflow (`examples/telemetry/`)

`examples/telemetry/` models a realistic **41-field `TelemetryEvent`** proto (embedded `Entity`, grouping factors `batch_group` & `group_instance`/`group_class`, `annotations` map, repeated `readings.{numeric,categorical,text}` with short text `note`, plus 28 realistic archival/audit/UI fields marked `IGNORED`):

| Format (`N = 10,000` records) | Uncompressed / Usable Size | B / record | Cold Decode (Go) | Warm Query (Go) |
| :--- | ---: | ---: | ---: | ---: |
| Minified JSON (`41` fields) | `17,090,613 B` | `1,709.1 B` | — | — |
| **`qpp` Binary Projection (`12` active + `1` derived)** | **`465,390 B`** | **`46.5 B`** (`36.7×` smaller) | **`0.62–1.42 ms`** | **`50–195 µs`** |

### Quickstart (60 Seconds)

```bash
# 1. Compile your protobuf FileDescriptorSet (.pb)
protoc --include_imports --descriptor_set_out=examples/telemetry/telemetry.pb \
  -I examples/telemetry examples/telemetry/telemetry.proto

# 2. Scaffold a fail-closed manifest (every field pre-marked IGNORED with strategy hints)
go run ./cmd/qpp init --descriptor examples/telemetry/telemetry.pb \
  --root TelemetryEvent --profile telemetry_demo --out /tmp/manifest_scaffold.json

# 3. Validate your curated manifest (12 active + 1 derived + 28 ignored)
go run ./cmd/qpp validate \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json

# 4. Generate protoset-specific Go (library + Cobra CLI + RUNBOOK.md) & Python (library + argparse CLI)
go run ./cmd/qpp gen \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json \
  --lang go --out examples/telemetry/generated \
  --pkg telemetryqpp --cli telemetry-qpp --json-key events \
  --import-path github.com/stephen-mcelhose/queryable-protobuf-projections/examples/telemetry/generated/telemetryqpp

go run ./cmd/qpp gen \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json \
  --lang python --out examples/telemetry/generated --pkg telemetry_qpp

# 5. Generate N=10,000 synthetic records, encode, and query
go run ./examples/telemetry/gen_data -n 10000 -out examples/telemetry/out/telemetry_10000.json
go run ./examples/telemetry/generated/cmd/telemetry-qpp encode \
  --descriptor examples/telemetry/telemetry.pb \
  --manifest examples/telemetry/manifest.json \
  --input examples/telemetry/out/telemetry_10000.json \
  --out examples/telemetry/out/telemetry_10000.bin

go run ./examples/telemetry/generated/cmd/telemetry-qpp search \
  --bin examples/telemetry/out/telemetry_10000.bin \
  --filter 'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"'
```

See **`examples/telemetry/RUNBOOK.md`** for the complete 60-second walkthrough, **`examples/grpc-service/RUNBOOK.md`** for the dual-mode SQLite + gRPC parity & PK-hydration reference service, and **`docs/RUNBOOK_ADOPTION.md`** for the step-by-step guide to adopting `qpp` in an existing protobuf / AIP service (topology selection, access-pattern & cardinality classification, and CI fail-closed gating).

---

## Repository Layout

- `pkg/projection/` — Pure stdlib Go core (`CompilePlan`, `Encode`, `Decode`, `QueryAST`, `Eval`, `ExtractUUIDs`)
- `pkg/codecs/` — Pluggable `PrefixPairU32` bijective codec plugin
- `pkg/protoadapter/` — Isolated `FileDescriptorSet` (`.pb`) loader
- `pkg/query/aip160/` — Zero-dependency Google AIP-160 filter lexer/parser/compiler
- `pkg/codegen/` — `qpp init` & `qpp gen` (Go library + Cobra CLI + Python library + `argparse` CLI + `RUNBOOK.md`)
- `cmd/qpp/` — Generic CLI (`init`, `validate`, `encode`, `search`, `gen`)
- `python/qpp/` — Wire-compatible Python runtime (`QPP\x00\x00\x00\x00\x01`)
- `examples/telemetry/` — End-to-end 41-field synthetic demo, generated Go/Python tools, and `RUNBOOK.md`

## License

MIT — see [LICENSE](LICENSE).
