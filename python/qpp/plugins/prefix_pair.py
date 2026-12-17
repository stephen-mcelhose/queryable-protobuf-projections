#!/usr/bin/env python3
"""Pluggable PrefixPairU32 bijective codec plugin (decoupled from core codec_registry.py)."""

from __future__ import annotations

import re
from typing import Any

import numpy as np

from codec_registry import BijectiveCodec, register_bijective_codec


def make_prefix_pair_u32(
    name: str,
    prefix_a: str,
    sep: str,
    bits_a: int,
    bits_b: int,
) -> BijectiveCodec:
    """Create a parameterized 32-bit bijective codec packing '<prefix_a><int_a><sep><int_b>'."""
    if not name:
        raise ValueError("Codec name must not be empty")
    if bits_a <= 0 or bits_b <= 0 or (bits_a + bits_b) != 32:
        raise ValueError(f"bits_a ({bits_a}) + bits_b ({bits_b}) must equal 32 with both > 0")

    pattern = re.compile(rf"^{re.escape(prefix_a)}(\d+){re.escape(sep)}(\d+)$")
    max_a = 1 << bits_a
    max_b = 1 << bits_b
    mask_b = max_b - 1

    def encode_one(raw: str | None, derived_prefix: str | None = None) -> int:
        if not raw:
            return 0
        m = pattern.match(raw)
        if not m:
            raise ValueError(f"{name}: invalid format {raw!r}")
        a, b = int(m.group(1)), int(m.group(2))
        if not (0 <= a < max_a):
            raise ValueError(f"{name}: upper value out of {bits_a}-bit bounds [0, {max_a}): {a}")
        if not (0 <= b < max_b):
            raise ValueError(f"{name}: lower value out of {bits_b}-bit bounds [0, {max_b}): {b}")
        if derived_prefix is not None and derived_prefix != f"{prefix_a}{a}":
            raise ValueError(f"{name}: derived prefix {derived_prefix!r} disagrees with {raw!r}")
        return (a << bits_b) | b

    def decode_one(u: int) -> tuple[int, int]:
        return (u >> bits_b, u & mask_b)

    def encode_column(
        values: list[Any], records: list[dict[str, Any]], opts: dict[str, Any]
    ) -> bytes:
        validate_key = opts.get("validate_derived_json")
        out = np.empty(len(values), dtype=np.uint32)
        for idx, val in enumerate(values):
            derived = records[idx].get(validate_key) if validate_key else None
            packed = encode_one(val, derived)
            if val:
                a, b = decode_one(packed)
                if f"{prefix_a}{a}{sep}{b}" != val:
                    raise ValueError(f"{name}: round-trip failed for {val!r}")
            out[idx] = packed
        return out.tobytes()

    def decode_column(buf: memoryview, offset: int, n: int) -> tuple[np.ndarray, int]:
        nbytes = n * 4
        arr = np.frombuffer(buf[offset : offset + nbytes], dtype=np.uint32).copy()
        return arr, offset + nbytes

    return BijectiveCodec(
        name=name,
        dtype="uint32",
        encode_column=encode_column,
        decode_column=decode_column,
    )


def register_default_codecs() -> None:
    """Register standard PrefixPairU32 codecs at composition roots."""
    register_bijective_codec(make_prefix_pair_u32("code_pair_u32", "G", "-I", 20, 12))
