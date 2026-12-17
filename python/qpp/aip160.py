#!/usr/bin/env python3
"""Zero-dependency AIP-160 filter parser/compiler to pure query_ast.Expr (https://google.aip.dev/160)."""

from __future__ import annotations

from dataclasses import dataclass
from typing import Any

from codec_registry import parse_iso_us
from query_ast import (
    AndExpr,
    BoolEqExpr,
    ChildClause,
    ChildMatchExpr,
    ColInExpr,
    Expr,
    FloatRangeExpr,
    MapHasKeyExpr,
    MapKVExpr,
    NotExpr,
    OrExpr,
    RangeExpr,
    match_all,
    validate_expr,
)


@dataclass(frozen=True)
class _Tok:
    kind: str  # EOF, IDENT, STRING, LPAREN, RPAREN, OP, MINUS, STAR
    val: str
    pos: int


def _lex(text: str) -> list[_Tok]:
    toks: list[_Tok] = []
    i, n = 0, len(text)
    while i < n:
        ch = text[i]
        if ch.isspace():
            i += 1
            continue
        if ch == "(":
            toks.append(_Tok("LPAREN", "(", i))
            i += 1
        elif ch == ")":
            toks.append(_Tok("RPAREN", ")", i))
            i += 1
        elif ch == "*":
            toks.append(_Tok("STAR", "*", i))
            i += 1
        elif ch in (":", "="):
            toks.append(_Tok("OP", ch, i))
            i += 1
        elif ch == "!":
            if i + 1 < n and text[i + 1] == "=":
                toks.append(_Tok("OP", "!=", i))
                i += 2
            else:
                raise ValueError(f"Unexpected '!' at position {i} (expected '!=')")
        elif ch in ("<", ">"):
            if i + 1 < n and text[i + 1] == "=":
                toks.append(_Tok("OP", text[i : i + 2], i))
                i += 2
            else:
                toks.append(_Tok("OP", ch, i))
                i += 1
        elif ch in ('"', "'"):
            q, start = ch, i
            i += 1
            chars: list[str] = []
            closed = False
            while i < n:
                if text[i] == "\\" and i + 1 < n:
                    chars.append(text[i + 1])
                    i += 2
                    continue
                if text[i] == q:
                    i += 1
                    closed = True
                    break
                chars.append(text[i])
                i += 1
            if not closed:
                raise ValueError(f"Unterminated string literal starting at position {start}")
            toks.append(_Tok("STRING", "".join(chars), start))
        elif ch == "-":
            if i + 1 < n and text[i + 1].isdigit():
                start = i
                i += 1
                while i < n and (text[i].isdigit() or text[i] == "."):
                    i += 1
                toks.append(_Tok("IDENT", text[start:i], start))
            else:
                toks.append(_Tok("MINUS", "-", i))
                i += 1
        else:
            start = i
            while i < n and (text[i].isalnum() or text[i] in "_./-"):
                i += 1
            if i == start:
                raise ValueError(f"Unexpected character {ch!r} at position {i}")
            toks.append(_Tok("IDENT", text[start:i], start))
    toks.append(_Tok("EOF", "", n))
    return toks


class _Parser:
    def __init__(self, ds: dict[str, Any], toks: list[_Tok]) -> None:
        self.ds = ds
        self.toks = toks
        self.pos = 0

    def peek(self) -> _Tok:
        return self.toks[self.pos]

    def next(self) -> _Tok:
        t = self.toks[self.pos]
        if self.pos < len(self.toks) - 1:
            self.pos += 1
        return t

    def parse_or(self) -> Expr:
        items = [self.parse_and()]
        while self.peek().kind == "IDENT" and self.peek().val == "OR":
            self.next()
            items.append(self.parse_and())
        return items[0] if len(items) == 1 else OrExpr(tuple(items))

    def parse_and(self) -> Expr:
        items = [self.parse_unary()]
        while True:
            t = self.peek()
            if t.kind in ("EOF", "RPAREN") or (t.kind == "IDENT" and t.val == "OR"):
                break
            if t.kind == "IDENT" and t.val == "AND":
                self.next()
            items.append(self.parse_unary())
        return items[0] if len(items) == 1 else AndExpr(tuple(items))

    def parse_unary(self) -> Expr:
        t = self.peek()
        if t.kind == "MINUS" or (t.kind == "IDENT" and t.val == "NOT"):
            self.next()
            return NotExpr(self.parse_unary())
        if t.kind == "LPAREN":
            self.next()
            inner = self.parse_or()
            if self.peek().kind != "RPAREN":
                raise ValueError(f"Expected ')' at position {self.peek().pos}")
            self.next()
            return inner
        return self.parse_comparison()

    def parse_comparison(self) -> Expr:
        ft = self.next()
        if ft.kind != "IDENT":
            raise ValueError(f"Expected field path at position {ft.pos}, got {ft.val!r}")
        ot = self.next()
        if ot.kind != "OP":
            raise ValueError(f"Expected operator after {ft.val!r} at position {ot.pos}")
        vt = self.next()
        if vt.kind not in ("STRING", "IDENT", "STAR"):
            raise ValueError(f"Expected value after {ft.val!r} {ot.val} at position {vt.pos}")
        return _compile_predicate(self.ds, ft.val, ot.val, vt)


def _compile_predicate(ds: dict[str, Any], field: str, op: str, vt: _Tok) -> Expr:
    # 1. Direct root column
    if field in ds["columns"]:
        cmeta = ds.get("col_meta", {}).get(field, {})
        strat = cmeta.get("strategy", "")
        if strat == "SHREDDED_MAP":
            if op != ":":
                raise ValueError(f"SHREDDED_MAP field {field!r} requires ':' operator")
            return MapHasKeyExpr(column=field, keys=(vt.val,))
        if strat == "TIMESTAMP":
            us = parse_iso_us(vt.val)
            return _int_range(field, op, us)
        if strat == "NUMERIC":
            return _float_range(field, op, float(vt.val))
        if strat == "ENUM" and cmeta.get("options", {}).get("mode") == "presence_bit":
            b = vt.val.lower() == "true"
            if vt.val.lower() not in ("true", "false"):
                raise ValueError(f"Boolean field {field!r} expects true/false, got {vt.val!r}")
            if op == "=":
                return BoolEqExpr(column=field, value=b)
            if op == "!=":
                return BoolEqExpr(column=field, value=not b)
            raise ValueError(f"Boolean field {field!r} does not support {op!r}")
        if op == "=":
            return ColInExpr(column=field, values=(vt.val,))
        if op == "!=":
            return NotExpr(ColInExpr(column=field, values=(vt.val,)))
        raise ValueError(f"Field {field!r} does not support operator {op!r}")

    # 2. Shredded map key: "<map_col>.<key>"
    if "." in field:
        prefix, key = field.split(".", 1)
        cmeta = ds.get("col_meta", {}).get(prefix, {})
        if prefix in ds["columns"] and cmeta.get("strategy") == "SHREDDED_MAP":
            if op == ":" and vt.kind == "STAR":
                return MapHasKeyExpr(column=prefix, keys=(key,))
            if op in (":", "="):
                return MapKVExpr(column=prefix, key=key, value=vt.val)
            if op == "!=":
                return NotExpr(MapKVExpr(column=prefix, key=key, value=vt.val))
            raise ValueError(f"Map key {field!r} does not support operator {op!r}")

    # 3. Repeated child table column
    for tbl_name, tbl in ds["tables"].items():
        if field in tbl["columns"]:
            cmeta = tbl.get("col_meta", {}).get(field, {})
            strat = cmeta.get("strategy", "")
            if strat == "NUMERIC":
                f = float(vt.val)
                if op == "=":
                    return ChildMatchExpr(tbl_name, (ChildClause(field, "EQ", (vt.val,)),))
                if op == "!=":
                    return NotExpr(ChildMatchExpr(tbl_name, (ChildClause(field, "EQ", (vt.val,)),)))
                if op == ">=":
                    return ChildMatchExpr(tbl_name, (ChildClause(field, "FLOAT_RANGE", lower=f, lower_inclusive=True),))
                if op == ">":
                    return ChildMatchExpr(tbl_name, (ChildClause(field, "FLOAT_RANGE", lower=f, lower_inclusive=False),))
                if op == "<=":
                    return ChildMatchExpr(tbl_name, (ChildClause(field, "FLOAT_RANGE", upper=f, upper_inclusive=True),))
                if op == "<":
                    return ChildMatchExpr(tbl_name, (ChildClause(field, "FLOAT_RANGE", upper=f, upper_inclusive=False),))
                raise ValueError(f"Child numeric field {field!r} does not support {op!r}")
            if op == "=":
                return ChildMatchExpr(tbl_name, (ChildClause(field, "EQ", (vt.val,)),))
            if op == "!=":
                return NotExpr(ChildMatchExpr(tbl_name, (ChildClause(field, "EQ", (vt.val,)),)))
            if op == ":":
                return ChildMatchExpr(tbl_name, (ChildClause(field, "SUBSTR", (vt.val,)),))
            raise ValueError(f"Child field {field!r} does not support {op!r}")

    raise KeyError(
        f"field {field!r} is not present in projection profile {ds['profile']!r} (ignored or unknown)"
    )


def _int_range(field: str, op: str, v: int) -> Expr:
    if op == "=":
        return RangeExpr(field, lower=v, lower_inclusive=True, upper=v, upper_inclusive=True)
    if op == "!=":
        return NotExpr(RangeExpr(field, lower=v, lower_inclusive=True, upper=v, upper_inclusive=True))
    if op == ">=":
        return RangeExpr(field, lower=v, lower_inclusive=True)
    if op == ">":
        return RangeExpr(field, lower=v, lower_inclusive=False)
    if op == "<=":
        return RangeExpr(field, upper=v, upper_inclusive=True)
    if op == "<":
        return RangeExpr(field, upper=v, upper_inclusive=False)
    raise ValueError(f"Timestamp field {field!r} does not support {op!r}")


def _float_range(field: str, op: str, v: float) -> Expr:
    if op == "=":
        return FloatRangeExpr(field, lower=v, lower_inclusive=True, upper=v, upper_inclusive=True)
    if op == "!=":
        return NotExpr(FloatRangeExpr(field, lower=v, lower_inclusive=True, upper=v, upper_inclusive=True))
    if op == ">=":
        return FloatRangeExpr(field, lower=v, lower_inclusive=True)
    if op == ">":
        return FloatRangeExpr(field, lower=v, lower_inclusive=False)
    if op == "<=":
        return FloatRangeExpr(field, upper=v, upper_inclusive=True)
    if op == "<":
        return FloatRangeExpr(field, upper=v, upper_inclusive=False)
    raise ValueError(f"Numeric field {field!r} does not support {op!r}")


def compile_aip160(ds: dict[str, Any], filter_str: str) -> Expr:
    """Parse and validate an AIP-160 filter string against ds."""
    if not filter_str or not filter_str.strip():
        return match_all()
    toks = _lex(filter_str)
    p = _Parser(ds, toks)
    expr = p.parse_or()
    if p.peek().kind != "EOF":
        raise ValueError(f"Unexpected token {p.peek().val!r} at position {p.peek().pos}")
    validate_expr(ds, expr)
    return expr
