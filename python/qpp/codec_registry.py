#!/usr/bin/env python3
"""Experiment 05: ADR-0003 EncodingStrategy enum, pluggable BIJECTIVE registry, and binary primitives."""

from __future__ import annotations

import struct
from collections import defaultdict
from dataclasses import dataclass
from datetime import datetime
from enum import IntEnum
from typing import Any, Callable

import numpy as np


class EncodingStrategy(IntEnum):
    """Canonical ADR-0003 field encoding strategies (fail-closed on UNSPECIFIED)."""

    ENCODING_UNSPECIFIED = 0
    NUMERIC = 1
    ENUM = 2
    BOUNDED = 3
    DICT = 3
    DICTIONARY = 3
    BIJECTIVE = 4
    TIMESTAMP = 5
    UUID = 6
    SHREDDED_MAP = 7
    TEXT_RESIDUAL = 8
    DERIVED = 9
    IGNORED = 10


STRATEGY_BY_NAME: dict[str, EncodingStrategy] = {s.name: s for s in EncodingStrategy}
STRATEGY_BY_NAME["DICT"] = EncodingStrategy.DICT
STRATEGY_BY_NAME["DICTIONARY"] = EncodingStrategy.DICTIONARY
STRATEGY_BY_NAME["BOUNDED"] = EncodingStrategy.BOUNDED

MAGIC_QPP = b"QPP\x00\x00\x00\x00\x01"

NUMERIC_DTYPES = {
    "f32": np.float32,
    "f64": np.float64,
    "i32": np.int32,
    "i64": np.int64,
    "u32": np.uint32,
    "u64": np.uint64,
}


# ---------------------------------------------------------------------------
# Pluggable BIJECTIVE Codec Registry (Pure Core — register plugins at entry)
# ---------------------------------------------------------------------------
@dataclass(frozen=True)
class BijectiveCodec:
    """Contract for any 1:1 bit-packed bijective column codec (ADR-0001 / Exp 04 plugins)."""

    name: str
    dtype: str  # numpy dtype name, e.g. "uint32", "uint64", "uint16"
    encode_column: Callable[[list[Any], list[dict[str, Any]], dict[str, Any]], bytes]
    decode_column: Callable[[memoryview, int, int], tuple[np.ndarray, int]]


BIJECTIVE_REGISTRY: dict[str, BijectiveCodec] = {}


def register_bijective_codec(codec: BijectiveCodec) -> None:
    BIJECTIVE_REGISTRY[codec.name] = codec


def get_bijective_codec(name: str) -> BijectiveCodec:
    if name not in BIJECTIVE_REGISTRY:
        raise KeyError(
            f"Unknown BIJECTIVE codec {name!r}. Registered: {sorted(BIJECTIVE_REGISTRY)}"
        )
    return BIJECTIVE_REGISTRY[name]


# ---------------------------------------------------------------------------
# Reusable Columnar Binary Primitives
# ---------------------------------------------------------------------------
def pack_string_table(strings: list[str]) -> bytes:
    buf = bytearray(struct.pack("<I", len(strings)))
    for s in strings:
        raw = s.encode("utf-8")
        buf.extend(struct.pack("<H", len(raw)))
        buf.extend(raw)
    return bytes(buf)


def unpack_string_table(buf: memoryview, offset: int) -> tuple[list[str], int]:
    (count,) = struct.unpack_from("<I", buf, offset)
    offset += 4
    strings: list[str] = []
    for _ in range(count):
        (slen,) = struct.unpack_from("<H", buf, offset)
        offset += 2
        strings.append(bytes(buf[offset : offset + slen]).decode("utf-8"))
        offset += slen
    return strings, offset


def pack_bitmask(present: list[bool]) -> bytes:
    n_bytes = (len(present) + 7) // 8
    out = bytearray(n_bytes)
    for idx, flag in enumerate(present):
        if flag:
            out[idx >> 3] |= 1 << (idx & 7)
    return bytes(out)


def unpack_bitmask(buf: memoryview, offset: int, n: int) -> tuple[np.ndarray, int]:
    n_bytes = (n + 7) // 8
    raw = np.frombuffer(buf[offset : offset + n_bytes], dtype=np.uint8)
    bits = np.unpackbits(raw, bitorder="little")[:n].astype(bool)
    return bits, offset + n_bytes


def pack_dict_column(values: list[str | None]) -> bytes:
    """Dictionary-encode strings into uint8 (<=254), uint16 (<=65534), or uint32; 0 = None."""
    vocab: dict[str, int] = {}
    ids: list[int] = []
    for v in values:
        if v is None:
            ids.append(0)
        else:
            s = str(v)
            vid = vocab.get(s)
            if vid is None:
                vid = len(vocab) + 1
                vocab[s] = vid
            ids.append(vid)
    vocab_list = [k for k, _ in sorted(vocab.items(), key=lambda kv: kv[1])]
    if len(vocab_list) < 255:
        dtype, flag = np.uint8, 1
    elif len(vocab_list) < 65535:
        dtype, flag = np.uint16, 2
    else:
        dtype, flag = np.uint32, 4
    arr = np.asarray(ids, dtype=dtype)
    header = struct.pack("<BI", flag, len(ids)) + pack_string_table(vocab_list)
    return header + arr.tobytes()


def unpack_dict_column(
    buf: memoryview, offset: int
) -> tuple[np.ndarray, dict[str, int], dict[int, str], int]:
    flag, count = struct.unpack_from("<BI", buf, offset)
    offset += 5
    vocab_list, offset = unpack_string_table(buf, offset)
    dtype = {1: np.uint8, 2: np.uint16, 4: np.uint32}[flag]
    nbytes = count * np.dtype(dtype).itemsize
    arr = np.frombuffer(buf[offset : offset + nbytes], dtype=dtype).copy()
    offset += nbytes
    vocab = {s: i + 1 for i, s in enumerate(vocab_list)}
    rev = {i + 1: s for i, s in enumerate(vocab_list)}
    return arr, vocab, rev, offset


def pack_shredded_map(maps: list[dict[str, Any] | None]) -> bytes:
    """Shred map<string,string> into header constants, promoted dense dicts, and sparse COO."""
    n = len(maps)
    row_id_dtype = np.uint16 if n < 65536 else np.uint32
    by_key: dict[str, list[tuple[int, str]]] = defaultdict(list)
    for idx, m in enumerate(maps):
        if m:
            for k, v in m.items():
                by_key[k].append((idx, str(v)))

    buf = bytearray(struct.pack("<I", len(by_key)))
    for k, pairs in sorted(by_key.items()):
        cov = len(pairs) / n if n else 0.0
        vals = [v for _, v in pairs]
        distinct = set(vals)
        if len(distinct) == 1 and cov == 1.0:
            buf.extend(struct.pack("<B", 1))
            buf.extend(pack_string_table([k, next(iter(distinct))]))
        elif len(distinct) == 1:
            buf.extend(struct.pack("<B", 2))
            buf.extend(pack_string_table([k, next(iter(distinct))]))
            present = [False] * n
            for r, _ in pairs:
                present[r] = True
            buf.extend(pack_bitmask(present))
        elif cov >= 0.1 and len(distinct) <= 254:
            buf.extend(struct.pack("<B", 3))
            buf.extend(pack_string_table([k]))
            dense: list[str | None] = [None] * n
            for r, v in pairs:
                dense[r] = v
            buf.extend(pack_dict_column(dense))
        else:
            buf.extend(struct.pack("<B", 4))
            buf.extend(pack_string_table([k]))
            rows = np.asarray([r for r, _ in pairs], dtype=row_id_dtype)
            buf.extend(struct.pack("<I", len(pairs)))
            buf.extend(rows.tobytes())
            buf.extend(pack_dict_column(vals))
    return bytes(buf)


def unpack_shredded_map(
    buf: memoryview, offset: int, n: int, row_id_bytes: int
) -> tuple[dict[str, dict[str, Any]], int]:
    row_id_dtype = np.uint16 if row_id_bytes == 2 else np.uint32
    (num_keys,) = struct.unpack_from("<I", buf, offset)
    offset += 4
    index: dict[str, dict[str, Any]] = {}
    for _ in range(num_keys):
        (tag,) = struct.unpack_from("<B", buf, offset)
        offset += 1
        if tag == 1:
            strs, offset = unpack_string_table(buf, offset)
            index[strs[0]] = {"kind": "const_full", "val": strs[1]}
        elif tag == 2:
            strs, offset = unpack_string_table(buf, offset)
            mask, offset = unpack_bitmask(buf, offset, n)
            index[strs[0]] = {"kind": "const_mask", "val": strs[1], "mask": mask}
        elif tag == 3:
            strs, offset = unpack_string_table(buf, offset)
            arr, vocab, _, offset = unpack_dict_column(buf, offset)
            index[strs[0]] = {"kind": "dense_dict", "arr": arr, "vocab": vocab}
        elif tag == 4:
            strs, offset = unpack_string_table(buf, offset)
            (cnt,) = struct.unpack_from("<I", buf, offset)
            offset += 4
            rbytes = cnt * row_id_bytes
            rows = np.frombuffer(buf[offset : offset + rbytes], dtype=row_id_dtype).copy()
            offset += rbytes
            arr, vocab, _, offset = unpack_dict_column(buf, offset)
            index[strs[0]] = {"kind": "sparse_coo", "rows": rows, "arr": arr, "vocab": vocab}
        else:
            raise ValueError(f"Unknown shredded map tag: {tag}")
    return index, offset


def parse_iso_us(ts: str | None) -> int:
    if not ts:
        return -1
    dt = datetime.fromisoformat(ts.replace("Z", "+00:00"))
    return int(dt.timestamp() * 1_000_000)
