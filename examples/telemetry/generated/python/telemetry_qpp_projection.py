#!/usr/bin/env python3
"""Generated QPP Python library for profile "telemetry_demo" (TelemetryEvent)."""

from __future__ import annotations

import sys
import time
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from aip160 import compile_aip160
from codec_registry import parse_iso_us
from decoder import decode_blob
from plugins.prefix_pair import register_default_codecs
from query_ast import (
    AndExpr, BoolEqExpr, ChildClause, ChildMatchExpr, ColInExpr,
    Expr, MapHasKeyExpr, MapKVExpr, RangeExpr, eval_expr, extract_uuids, match_all,
)

ID_COLUMN = "event_id"

def load(bin_path: Path | str) -> dict[str, Any]:
    register_default_codecs()
    if str(bin_path) == "-":
        return decode_blob(sys.stdin.buffer.read())
    return decode_blob(Path(bin_path).read_bytes())


@dataclass
class Filter:
    event_id: list[str] = field(default_factory=list)
    batch_group: list[str] = field(default_factory=list)
    group_instance: list[str] = field(default_factory=list)
    entity_source: list[str] = field(default_factory=list)
    entity_id: list[str] = field(default_factory=list)
    recorded_at_after: str = ""
    recorded_at_before: str = ""
    include_deleted: bool = False
    annotations_keys: list[str] = field(default_factory=list)
    annotations_kv: dict[str, str] = field(default_factory=dict)
    readings_metric_code: list[str] = field(default_factory=list)
    readings_numeric_value_min: float | None = None
    readings_numeric_value_max: float | None = None
    readings_categorical_label: list[str] = field(default_factory=list)
    readings_text_note_contains: str = ""


def to_expr(flt: Filter) -> Expr:
    clauses: list[Expr] = []
    if flt.event_id:
        clauses.append(ColInExpr(column="event_id", values=tuple(flt.event_id)))
    if flt.batch_group:
        clauses.append(ColInExpr(column="batch_group", values=tuple(flt.batch_group)))
    if flt.group_instance:
        clauses.append(ColInExpr(column="group_instance", values=tuple(flt.group_instance)))
    if flt.entity_source:
        clauses.append(ColInExpr(column="entity.source", values=tuple(flt.entity_source)))
    if flt.entity_id:
        clauses.append(ColInExpr(column="entity.id", values=tuple(flt.entity_id)))
    if flt.recorded_at_after or flt.recorded_at_before:
        clauses.append(RangeExpr(column="recorded_at", lower=parse_iso_us(flt.recorded_at_after) if flt.recorded_at_after else None, lower_inclusive=True, upper=parse_iso_us(flt.recorded_at_before) if flt.recorded_at_before else None, upper_inclusive=False))
    if not flt.include_deleted:
        clauses.append(BoolEqExpr(column="deleted", value=False))
    if flt.annotations_keys:
        clauses.append(MapHasKeyExpr(column="annotations", keys=tuple(flt.annotations_keys)))
    for k, v in flt.annotations_kv.items():
        clauses.append(MapKVExpr(column="annotations", key=k, value=v))
    cclauses: list[ChildClause] = []
    if flt.readings_numeric_value_min is not None or flt.readings_numeric_value_max is not None:
        cclauses.append(ChildClause(column="readings.numeric.value", op="FLOAT_RANGE", lower=flt.readings_numeric_value_min, lower_inclusive=True, upper=flt.readings_numeric_value_max, upper_inclusive=True))
    if cclauses and flt.readings_metric_code:
        cclauses.append(ChildClause(column="readings.metric_code", op="IN", values=tuple(flt.readings_metric_code)))
    if cclauses:
        clauses.append(ChildMatchExpr(table="readings:numeric", clauses=tuple(cclauses)))
    cclauses: list[ChildClause] = []
    if flt.readings_categorical_label:
        cclauses.append(ChildClause(column="readings.categorical.label", op="IN", values=tuple(flt.readings_categorical_label)))
    if cclauses and flt.readings_metric_code:
        cclauses.append(ChildClause(column="readings.metric_code", op="IN", values=tuple(flt.readings_metric_code)))
    if cclauses:
        clauses.append(ChildMatchExpr(table="readings:categorical", clauses=tuple(cclauses)))
    cclauses: list[ChildClause] = []
    if flt.readings_text_note_contains:
        cclauses.append(ChildClause(column="readings.text.note", op="SUBSTR", values=(flt.readings_text_note_contains,)))
    if cclauses and flt.readings_metric_code:
        cclauses.append(ChildClause(column="readings.metric_code", op="IN", values=tuple(flt.readings_metric_code)))
    if cclauses:
        clauses.append(ChildMatchExpr(table="readings:text", clauses=tuple(cclauses)))
    if not clauses:
        return match_all()
    return clauses[0] if len(clauses) == 1 else AndExpr(tuple(clauses))


def search(ds: dict[str, Any], flt: Filter) -> tuple[list[str], float]:
    t0 = time.perf_counter()
    rows, _ = eval_expr(ds, to_expr(flt))
    ids = extract_uuids(ds, ID_COLUMN, rows) if ID_COLUMN else [str(int(r)) for r in rows]
    return ids, (time.perf_counter() - t0) * 1e6


def search_aip160(ds: dict[str, Any], filter_str: str) -> tuple[list[str], float]:
    t0 = time.perf_counter()
    rows, _ = eval_expr(ds, compile_aip160(ds, filter_str))
    ids = extract_uuids(ds, ID_COLUMN, rows) if ID_COLUMN else [str(int(r)) for r in rows]
    return ids, (time.perf_counter() - t0) * 1e6
