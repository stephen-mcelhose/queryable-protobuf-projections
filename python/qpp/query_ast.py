#!/usr/bin/env python3
"""Pure, schema-agnostic QueryAST and evaluator for decoded QPP projections (zero domain terms)."""

from __future__ import annotations

import time
from dataclasses import dataclass, field
from typing import Any

import numpy as np


class Expr:
    """Base node for pure schema-agnostic query predicates."""

    def validate(self, ds: dict[str, Any]) -> None:
        raise NotImplementedError

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        raise NotImplementedError


@dataclass(frozen=True)
class ConstExpr(Expr):
    match: bool

    def validate(self, ds: dict[str, Any]) -> None:
        return None

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        if not self.match:
            mask[:] = False


def match_all() -> Expr:
    return ConstExpr(match=True)


def match_none() -> Expr:
    return ConstExpr(match=False)


@dataclass(frozen=True)
class AndExpr(Expr):
    children: tuple[Expr, ...]

    def validate(self, ds: dict[str, Any]) -> None:
        for c in self.children:
            c.validate(ds)

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        for c in self.children:
            c.eval_mask(ds, mask)
            if not np.any(mask):
                return


@dataclass(frozen=True)
class OrExpr(Expr):
    children: tuple[Expr, ...]

    def validate(self, ds: dict[str, Any]) -> None:
        for c in self.children:
            c.validate(ds)

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        if not self.children:
            mask[:] = False
            return
        acc = np.zeros_like(mask)
        for c in self.children:
            sub = mask.copy()
            c.eval_mask(ds, sub)
            acc |= sub
        mask &= acc


@dataclass(frozen=True)
class NotExpr(Expr):
    inner: Expr

    def validate(self, ds: dict[str, Any]) -> None:
        self.inner.validate(ds)

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        sub = mask.copy()
        self.inner.eval_mask(ds, sub)
        mask &= ~sub


@dataclass(frozen=True)
class ColInExpr(Expr):
    column: str
    values: tuple[str, ...]

    def validate(self, ds: dict[str, Any]) -> None:
        if self.column not in ds["columns"]:
            raise KeyError(
                f"field {self.column!r} is not present in projection profile {ds['profile']!r} (ignored or unknown)"
            )

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        if not self.values:
            mask[:] = False
            return
        col = ds["columns"][self.column]
        strat = _col_strategy(ds, self.column)

        if strat == "UUID":
            u_idx = ds.get("uuid_index", {}).get(self.column)
            hits = np.zeros_like(mask)
            if u_idx is not None:
                for v in self.values:
                    row = u_idx.get(v)
                    if row is not None:
                        hits[row] = True
            else:
                want = set(self.values)
                for i, u in enumerate(col):
                    if u in want:
                        hits[i] = True
            mask &= hits
            return

        if isinstance(col, dict) and "vocab" in col:
            _eval_dict_in(col, self.values, mask)
            return

        if isinstance(col, np.ndarray) and col.dtype == np.bool_:
            want_t = any(v.lower() in ("true", "1") for v in self.values)
            want_f = any(v.lower() in ("false", "0") for v in self.values)
            if not want_t and not want_f:
                mask[:] = False
            elif want_t and not want_f:
                mask &= col
            elif want_f and not want_t:
                mask &= ~col
            return

        if isinstance(col, np.ndarray) and np.issubdtype(col.dtype, np.integer):
            want_ints = []
            for v in self.values:
                try:
                    want_ints.append(int(v))
                except ValueError:
                    pass
            if not want_ints:
                mask[:] = False
                return
            mask &= np.isin(col, want_ints)
            return

        if isinstance(col, np.ndarray) and np.issubdtype(col.dtype, np.floating):
            want_f = []
            for v in self.values:
                try:
                    want_f.append(float(v))
                except ValueError:
                    pass
            if not want_f:
                mask[:] = False
                return
            mask &= np.isin(col, want_f)
            return

        if isinstance(col, list):
            want = set(self.values)
            mask &= np.fromiter((s in want for s in col), dtype=bool, count=len(col))
            return

        raise ValueError(f"column {self.column!r} does not support equality/IN")


@dataclass(frozen=True)
class BoolEqExpr(Expr):
    column: str
    value: bool

    def validate(self, ds: dict[str, Any]) -> None:
        if self.column not in ds["columns"]:
            raise KeyError(
                f"field {self.column!r} is not present in projection profile {ds['profile']!r} (ignored or unknown)"
            )

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        col = ds["columns"][self.column]
        mask &= col if self.value else ~col


@dataclass(frozen=True)
class RangeExpr(Expr):
    column: str
    lower: int | None = None
    lower_inclusive: bool = True
    upper: int | None = None
    upper_inclusive: bool = False

    def validate(self, ds: dict[str, Any]) -> None:
        if self.column not in ds["columns"]:
            raise KeyError(
                f"field {self.column!r} is not present in projection profile {ds['profile']!r} (ignored or unknown)"
            )

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        arr = ds["columns"][self.column]
        if _col_strategy(ds, self.column) == "TIMESTAMP":
            mask &= arr != 0
        if self.lower is not None:
            mask &= (arr >= self.lower) if self.lower_inclusive else (arr > self.lower)
        if self.upper is not None:
            mask &= (arr <= self.upper) if self.upper_inclusive else (arr < self.upper)


@dataclass(frozen=True)
class FloatRangeExpr(Expr):
    column: str
    lower: float | None = None
    lower_inclusive: bool = True
    upper: float | None = None
    upper_inclusive: bool = False

    def validate(self, ds: dict[str, Any]) -> None:
        if self.column not in ds["columns"]:
            raise KeyError(
                f"field {self.column!r} is not present in projection profile {ds['profile']!r} (ignored or unknown)"
            )

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        arr = ds["columns"][self.column]
        if self.lower is not None:
            mask &= (arr >= self.lower) if self.lower_inclusive else (arr > self.lower)
        if self.upper is not None:
            mask &= (arr <= self.upper) if self.upper_inclusive else (arr < self.upper)


@dataclass(frozen=True)
class MapHasKeyExpr(Expr):
    column: str
    keys: tuple[str, ...]

    def validate(self, ds: dict[str, Any]) -> None:
        if self.column not in ds["columns"]:
            raise KeyError(
                f"field {self.column!r} is not present in projection profile {ds['profile']!r} (ignored or unknown)"
            )

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        smap = ds["columns"][self.column]
        hit = np.zeros_like(mask)
        for k in self.keys:
            entry = smap.get(k)
            if entry is None:
                continue
            kind = entry["kind"]
            if kind == "const_full":
                hit[:] = True
            elif kind == "const_mask":
                hit |= entry["mask"]
            elif kind == "dense_dict":
                hit |= entry["arr"] != 0
            elif kind == "sparse_coo":
                hit[entry["rows"]] = True
        mask &= hit


@dataclass(frozen=True)
class MapKVExpr(Expr):
    column: str
    key: str
    value: str

    def validate(self, ds: dict[str, Any]) -> None:
        if self.column not in ds["columns"]:
            raise KeyError(
                f"field {self.column!r} is not present in projection profile {ds['profile']!r} (ignored or unknown)"
            )

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        entry = ds["columns"][self.column].get(self.key)
        if entry is None:
            mask[:] = False
            return
        kind = entry["kind"]
        if kind == "const_full":
            if entry["val"] != self.value:
                mask[:] = False
        elif kind == "const_mask":
            if entry["val"] != self.value:
                mask[:] = False
            else:
                mask &= entry["mask"]
        elif kind == "dense_dict":
            cid = entry["vocab"].get(self.value)
            if cid is None:
                mask[:] = False
            else:
                mask &= entry["arr"] == cid
        elif kind == "sparse_coo":
            cid = entry["vocab"].get(self.value)
            if cid is None:
                mask[:] = False
            else:
                rows = entry["rows"][entry["arr"] == cid]
                hit = np.zeros_like(mask)
                hit[rows] = True
                mask &= hit


@dataclass(frozen=True)
class ChildClause:
    column: str
    op: str  # "EQ", "IN", "SUBSTR", "FLOAT_RANGE"
    values: tuple[str, ...] = field(default_factory=tuple)
    lower: float | None = None
    lower_inclusive: bool = True
    upper: float | None = None
    upper_inclusive: bool = False


@dataclass(frozen=True)
class ChildMatchExpr(Expr):
    table: str
    clauses: tuple[ChildClause, ...]

    def validate(self, ds: dict[str, Any]) -> None:
        if self.table not in ds["tables"]:
            raise KeyError(
                f"child table {self.table!r} is not present in projection profile {ds['profile']!r} (ignored or unknown)"
            )
        tcols = ds["tables"][self.table]["columns"]
        for cl in self.clauses:
            if cl.column not in tcols:
                raise KeyError(f"child column {cl.column!r} is not present in table {self.table!r}")

    def eval_mask(self, ds: dict[str, Any], mask: np.ndarray) -> None:
        tbl = ds["tables"][self.table]
        m = tbl["m"]
        if m == 0:
            mask[:] = False
            return
        cmask = np.ones(m, dtype=bool)
        for cl in self.clauses:
            col = tbl["columns"][cl.column]
            if cl.op in ("EQ", "IN"):
                if isinstance(col, dict) and "vocab" in col:
                    _eval_dict_in(col, cl.values, cmask)
                elif isinstance(col, list):
                    want = set(cl.values)
                    cmask &= np.fromiter((s in want for s in col), dtype=bool, count=m)
                elif isinstance(col, np.ndarray):
                    want_f = [float(v) for v in cl.values]
                    cmask &= np.isin(col, want_f)
            elif cl.op == "SUBSTR":
                needle = cl.values[0].lower() if cl.values else ""
                if isinstance(col, list):
                    cmask &= np.fromiter((needle in s.lower() for s in col), dtype=bool, count=m)
                elif isinstance(col, dict) and "rev" in col:
                    valid = [idx + 1 for idx, s in enumerate(col["rev"]) if needle in s.lower()]
                    if not valid:
                        cmask[:] = False
                    else:
                        cmask &= np.isin(col["arr"], valid)
            elif cl.op == "FLOAT_RANGE":
                if cl.lower is not None:
                    cmask &= (col >= cl.lower) if cl.lower_inclusive else (col > cl.lower)
                if cl.upper is not None:
                    cmask &= (col <= cl.upper) if cl.upper_inclusive else (col < cl.upper)
            if not np.any(cmask):
                mask[:] = False
                return
        hit = np.zeros_like(mask)
        hit[tbl["row_id"][cmask]] = True
        mask &= hit


def _col_strategy(ds: dict[str, Any], path: str) -> str:
    cm = ds.get("col_meta", {}).get(path)
    return cm["strategy"] if cm else ""


def _eval_dict_in(dc: dict[str, Any], values: tuple[str, ...], mask: np.ndarray) -> None:
    vocab = dc["vocab"]
    arr = dc["arr"]
    if len(values) == 1:
        cid = vocab.get(values[0])
        if cid is None:
            mask[:] = False
        else:
            mask &= arr == cid
        return
    cids = [vocab[v] for v in values if v in vocab]
    if not cids:
        mask[:] = False
        return
    mask &= np.isin(arr, cids)


def validate_expr(ds: dict[str, Any], expr: Expr | None) -> None:
    if expr is not None:
        expr.validate(ds)


def eval_expr(ds: dict[str, Any], expr: Expr | None) -> tuple[np.ndarray, float]:
    """Validate and evaluate expr against ds; returns (matched_row_indices, elapsed_us)."""
    validate_expr(ds, expr)
    t0 = time.perf_counter()
    mask = np.ones(ds["n"], dtype=bool)
    if expr is not None:
        expr.eval_mask(ds, mask)
    rows = np.flatnonzero(mask)
    elapsed_us = (time.perf_counter() - t0) * 1e6
    return rows, elapsed_us


def extract_uuids(ds: dict[str, Any], id_col: str, rows: np.ndarray) -> list[str]:
    if id_col not in ds["columns"]:
        raise KeyError(f"id column {id_col!r} is not present in projection profile {ds['profile']!r}")
    uuids = ds["columns"][id_col]
    return [uuids[int(r)] for r in rows]
