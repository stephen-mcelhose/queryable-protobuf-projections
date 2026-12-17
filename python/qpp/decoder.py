#!/usr/bin/env python3
"""Generic self-describing columnar decoder (`QPP\x00\x00\x00\x00\x01`).

Decodes any binary blob produced by `encoder.py` strictly from disk bytes
(zero JSON, zero `.proto`, and zero manifest required at read time).
"""

from __future__ import annotations

import json
import struct
import uuid
from typing import Any

import numpy as np

from codec_registry import (
    MAGIC_QPP,
    NUMERIC_DTYPES,
    STRATEGY_BY_NAME,
    EncodingStrategy,
    get_bijective_codec,
    unpack_bitmask,
    unpack_dict_column,
    unpack_shredded_map,
    unpack_string_table,
)


def _decode_column(
    mv: memoryview,
    offset: int,
    n: int,
    row_id_bytes: int,
    col_meta: dict[str, Any],
) -> tuple[Any, int]:
    strat = STRATEGY_BY_NAME[col_meta["strategy"]]
    opts = col_meta.get("options", {})

    if strat == EncodingStrategy.UUID:
        out = [
            str(uuid.UUID(bytes=bytes(mv[offset + i * 16 : offset + (i + 1) * 16])))
            for i in range(n)
        ]
        return out, offset + n * 16

    if strat == EncodingStrategy.BIJECTIVE:
        codec = get_bijective_codec(opts["codec"])
        return codec.decode_column(mv, offset, n)

    if strat == EncodingStrategy.ENUM and opts.get("mode") == "presence_bit":
        return unpack_bitmask(mv, offset, n)

    if strat in (EncodingStrategy.BOUNDED, EncodingStrategy.ENUM):
        arr, vocab, rev, offset = unpack_dict_column(mv, offset)
        return {"arr": arr, "vocab": vocab, "rev": rev}, offset

    if strat == EncodingStrategy.NUMERIC:
        dtype = NUMERIC_DTYPES[opts.get("precision", "f32")]
        nbytes = n * np.dtype(dtype).itemsize
        arr = np.frombuffer(mv[offset : offset + nbytes], dtype=dtype).copy()
        return arr, offset + nbytes

    if strat == EncodingStrategy.TIMESTAMP:
        nbytes = n * 8
        arr = np.frombuffer(mv[offset : offset + nbytes], dtype=np.int64).copy()
        return arr, offset + nbytes

    if strat == EncodingStrategy.SHREDDED_MAP:
        return unpack_shredded_map(mv, offset, n, row_id_bytes)

    if strat == EncodingStrategy.TEXT_RESIDUAL:
        return unpack_string_table(mv, offset)

    raise ValueError(f"Unsupported strategy in binary metadata: {strat.name}")


def decode_blob(blob: bytes) -> dict[str, Any]:
    """Decode a `QPP\x00\x00\x00\x00\x01` binary artifact strictly from bytes."""
    mv = memoryview(blob)
    hdr_size = struct.calcsize("<8sIBI")
    magic, n, row_id_bytes, meta_len = struct.unpack_from("<8sIBI", mv, 0)
    if magic != MAGIC_QPP:
        raise ValueError(f"Bad magic: {magic!r} (expected {MAGIC_QPP!r})")

    offset = hdr_size
    meta = json.loads(bytes(mv[offset : offset + meta_len]).decode("utf-8"))
    offset += meta_len
    row_id_dtype = np.uint16 if row_id_bytes == 2 else np.uint32

    columns: dict[str, Any] = {}
    col_meta: dict[str, dict[str, Any]] = {}
    uuid_index: dict[str, dict[str, int]] = {}
    for cmeta in meta["root_cols"]:
        val, offset = _decode_column(mv, offset, n, row_id_bytes, cmeta)
        path = cmeta["path"]
        columns[path] = val
        col_meta[path] = cmeta
        if cmeta["strategy"] == EncodingStrategy.UUID.name:
            uuid_index[path] = {u: i for i, u in enumerate(val)}

    tables: dict[str, dict[str, Any]] = {}
    for tmeta in meta["child_tables"]:
        m = tmeta["row_count"]
        rbytes = m * row_id_bytes
        row_id = np.frombuffer(mv[offset : offset + rbytes], dtype=row_id_dtype).copy()
        offset += rbytes
        tcols: dict[str, Any] = {}
        tcol_meta: dict[str, dict[str, Any]] = {}
        for cmeta in tmeta["cols"]:
            val, offset = _decode_column(mv, offset, m, row_id_bytes, cmeta)
            tcols[cmeta["path"]] = val
            tcol_meta[cmeta["path"]] = cmeta
        tables[tmeta["name"]] = {"m": m, "row_id": row_id, "columns": tcols, "col_meta": tcol_meta}

    if offset != len(blob):
        raise ValueError(f"Trailing bytes after decode: consumed {offset} / {len(blob)} B")

    return {
        "profile": meta["profile"],
        "root": meta["root"],
        "n": n,
        "columns": columns,
        "col_meta": col_meta,
        "uuid_index": uuid_index,
        "tables": tables,
    }
