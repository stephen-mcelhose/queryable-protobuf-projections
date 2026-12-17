#!/usr/bin/env python3
"""Experiment 05: Generic schema-driven protobuf columnar encoder.

Consumes a CompiledPlan (from FileDescriptorSet + ADR-0003 sidecar manifest) and
encodes JSON-serialized protobuf records into a self-describing columnar binary
artifact (`QPP\x00\x00\x00\x00\x01`). Zero message-specific hardcoding.
"""

from __future__ import annotations

import json
import struct
import uuid
from collections import defaultdict
from typing import Any

import numpy as np

from codec_registry import (
    MAGIC_QPP,
    NUMERIC_DTYPES,
    EncodingStrategy,
    get_bijective_codec,
    pack_bitmask,
    pack_dict_column,
    pack_shredded_map,
    pack_string_table,
    parse_iso_us,
)
from descriptor_validator import ColumnSpec, CompiledPlan


def _extract_nested(obj: Any, path: tuple[str, ...], fallback_leaf: str | None = None) -> Any:
    cur = obj
    for idx, key in enumerate(path):
        if not isinstance(cur, dict):
            return None
        if key in cur:
            cur = cur[key]
        elif idx == len(path) - 1 and fallback_leaf and fallback_leaf in cur:
            cur = cur[fallback_leaf]
        else:
            return None
    return cur


def _encode_column_values(
    col: ColumnSpec, values: list[Any], records: list[dict[str, Any]]
) -> bytes:
    strat = col.strategy
    opts = col.options

    if strat == EncodingStrategy.UUID:
        out = bytearray(len(values) * 16)
        for idx, v in enumerate(values):
            if v:
                out[idx * 16 : (idx + 1) * 16] = uuid.UUID(str(v)).bytes
        return bytes(out)

    if strat == EncodingStrategy.BIJECTIVE:
        codec = get_bijective_codec(opts["codec"])
        return codec.encode_column(values, records, opts)

    if strat == EncodingStrategy.ENUM and opts.get("mode") == "presence_bit":
        return pack_bitmask([v is not None for v in values])

    if strat in (EncodingStrategy.BOUNDED, EncodingStrategy.ENUM):
        return pack_dict_column([None if v is None else str(v) for v in values])

    if strat == EncodingStrategy.NUMERIC:
        dtype = NUMERIC_DTYPES[opts.get("precision", "f32")]
        arr = np.asarray([0 if v is None else v for v in values], dtype=dtype)
        return arr.tobytes()

    if strat == EncodingStrategy.TIMESTAMP:
        arr = np.asarray([parse_iso_us(v) for v in values], dtype=np.int64)
        return arr.tobytes()

    if strat == EncodingStrategy.SHREDDED_MAP:
        return pack_shredded_map(values)

    if strat == EncodingStrategy.TEXT_RESIDUAL:
        return pack_string_table(["" if v is None else str(v) for v in values])

    raise ValueError(f"Unsupported encoding strategy for column {col.proto_path!r}: {strat.name}")


def encode_records(
    plan: CompiledPlan, records: list[dict[str, Any]]
) -> tuple[bytes, dict[str, int]]:
    """Encode records strictly according to CompiledPlan; returns (blob, component_bytes)."""
    n = len(records)
    row_id_bytes = 2 if n < 65536 else 4
    row_id_dtype = np.uint16 if row_id_bytes == 2 else np.uint32

    root_cols: list[ColumnSpec] = []
    # Group repeated columns by repeated_root; separate shared (branch=None) vs branch-specific
    rep_shared: dict[str, list[ColumnSpec]] = defaultdict(list)
    rep_branches: dict[str, dict[str | None, list[ColumnSpec]]] = defaultdict(lambda: defaultdict(list))
    rep_json_key: dict[str, str] = {}
    branch_json_key: dict[tuple[str, str], str] = {}

    for col in plan.columns:
        if col.repeated_root is None:
            root_cols.append(col)
        else:
            assert col.repeated_json_key is not None
            rep_json_key[col.repeated_root] = col.repeated_json_key
            if col.oneof_branch is None:
                rep_shared[col.repeated_root].append(col)
            else:
                assert col.oneof_branch_json is not None
                rep_branches[col.repeated_root][col.oneof_branch].append(col)
                branch_json_key[(col.repeated_root, col.oneof_branch)] = col.oneof_branch_json

    payload_chunks: list[bytes] = []
    component_bytes: dict[str, int] = {}
    root_meta: list[dict[str, Any]] = []

    # 1. Encode root-level columns
    for col in root_cols:
        fb = col.options.get("fallback_json")
        vals = [_extract_nested(rec, col.json_path, fallback_leaf=fb) for rec in records]
        raw = _encode_column_values(col, vals, records)
        payload_chunks.append(raw)
        component_bytes[col.proto_path] = len(raw)
        root_meta.append(
            {"path": col.proto_path, "strategy": col.strategy.name, "options": col.options}
        )

    # 2. Encode repeated child tables (split automatically by proto oneof branches if present)
    child_meta: list[dict[str, Any]] = []
    for rep_root in sorted(set(rep_shared.keys()) | set(rep_branches.keys())):
        rjson = rep_json_key[rep_root]
        branches = rep_branches.get(rep_root)
        if branches:
            branch_items = [(bname, rep_shared[rep_root] + bcols) for bname, bcols in branches.items()]
        else:
            branch_items = [(None, rep_shared[rep_root])]

        for bname, cols in branch_items:
            table_name = f"{rep_root}:{bname}" if bname else rep_root
            bjson = branch_json_key[(rep_root, bname)] if bname else None
            is_text_table = any(c.strategy == EncodingStrategy.TEXT_RESIDUAL for c in cols)
            branch_cols = [c for c in cols if c.oneof_branch == bname] if bname else cols

            row_ids: list[int] = []
            col_vals: list[list[Any]] = [[] for _ in cols]

            for r_idx, rec in enumerate(records):
                items = rec.get(rjson)
                if not items:
                    continue
                for elem in items:
                    if not isinstance(elem, dict):
                        continue
                    if bjson is not None and bjson not in elem:
                        continue
                    # Extract relative to the repeated element (strip leading repeated_json_key)
                    extracted = [
                        _extract_nested(elem, c.json_path[1:], fallback_leaf=c.options.get("fallback_json"))
                        for c in cols
                    ]
                    if is_text_table:
                        # Sparse residual text: only emit rows with non-empty text
                        txt_vals = [
                            extracted[i]
                            for i, c in enumerate(cols)
                            if c.strategy == EncodingStrategy.TEXT_RESIDUAL
                        ]
                        if not any(txt_vals):
                            continue
                    elif bjson is not None:
                        # Skip branch rows where all branch-specific values are absent,
                        # or where any column marked `required: true` is missing.
                        b_indices = [i for i, c in enumerate(cols) if c in branch_cols]
                        if all(extracted[i] is None for i in b_indices):
                            continue
                        if any(extracted[i] is None for i, c in enumerate(cols) if c.options.get("required")):
                            continue

                    row_ids.append(r_idx)
                    for i, v in enumerate(extracted):
                        col_vals[i].append(v)

            row_id_raw = np.asarray(row_ids, dtype=row_id_dtype).tobytes()
            payload_chunks.append(row_id_raw)
            table_bytes = len(row_id_raw)
            t_col_meta: list[dict[str, Any]] = []

            for c, vals in zip(cols, col_vals):
                raw = _encode_column_values(c, vals, records)
                payload_chunks.append(raw)
                table_bytes += len(raw)
                t_col_meta.append(
                    {"path": c.proto_path, "strategy": c.strategy.name, "options": c.options}
                )

            component_bytes[table_name] = table_bytes
            child_meta.append(
                {
                    "name": table_name,
                    "repeated_root": rep_root,
                    "oneof_branch": bname,
                    "row_count": len(row_ids),
                    "cols": t_col_meta,
                }
            )

    meta_bytes = json.dumps(
        {
            "profile": plan.profile,
            "root": plan.root_message_short,
            "root_cols": root_meta,
            "child_tables": child_meta,
        },
        separators=(",", ":"),
    ).encode("utf-8")

    hdr = struct.pack("<8sIBI", MAGIC_QPP, n, row_id_bytes, len(meta_bytes))
    component_bytes["_header_and_meta"] = len(hdr) + len(meta_bytes)
    blob = b"".join([hdr, meta_bytes, *payload_chunks])
    return blob, component_bytes
