package codegen

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// PythonGenOptions configures Python library + stdlib argparse CLI generation.
type PythonGenOptions struct {
	ModuleName string // e.g. "telemetry_qpp"
}

// GeneratedPython holds the generated Python library module and thin argparse CLI.
type GeneratedPython struct {
	LibraryFile string // <module>_projection.py
	CLIFile     string // <module>_cli.py
}

// GeneratePython generates a typed Python library module and a thin stdlib argparse CLI wrapper.
func GeneratePython(plan projection.CompiledPlan, opts PythonGenOptions) (GeneratedPython, error) {
	if opts.ModuleName == "" {
		opts.ModuleName = strings.ToLower(plan.Profile)
	}
	fields, idCol := collectActiveFields(plan)
	return GeneratedPython{
		LibraryFile: renderPythonLibrary(plan, fields, idCol),
		CLIFile:     renderPythonCLI(plan, opts, fields),
	}, nil
}

func toSnake(path string) string {
	return strings.NewReplacer(".", "_", "-", "_", ":", "_").Replace(strings.ToLower(path))
}

func renderPythonLibrary(plan projection.CompiledPlan, fields []activeField, idCol string) string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "#!/usr/bin/env python3\n\"\"\"Generated QPP Python library for profile %q (%s).\"\"\"\n\n", plan.Profile, plan.RootShortName)
	b.WriteString("from __future__ import annotations\n\n")
	b.WriteString("import sys\nimport time\nfrom dataclasses import dataclass, field\nfrom pathlib import Path\nfrom typing import Any\n\n")
	b.WriteString("from aip160 import compile_aip160\nfrom codec_registry import parse_iso_us\nfrom decoder import decode_blob\nfrom plugins.prefix_pair import register_default_codecs\n")
	b.WriteString("from query_ast import (\n    AndExpr, BoolEqExpr, ChildClause, ChildMatchExpr, ColInExpr,\n    Expr, MapHasKeyExpr, MapKVExpr, RangeExpr, eval_expr, extract_uuids, match_all,\n)\n\n")
	fmt.Fprintf(&b, "ID_COLUMN = %q\n\n", idCol)

	b.WriteString("def load(bin_path: Path | str) -> dict[str, Any]:\n")
	b.WriteString("    register_default_codecs()\n    if str(bin_path) == \"-\":\n        return decode_blob(sys.stdin.buffer.read())\n    return decode_blob(Path(bin_path).read_bytes())\n\n\n")

	b.WriteString("@dataclass\nclass Filter:\n")
	for _, f := range fields {
		sn := toSnake(f.Col.ProtoPath)
		if f.IsChild {
			switch f.Col.Strategy {
			case projection.StrategyNumeric:
				fmt.Fprintf(&b, "    %s_min: float | None = None\n    %s_max: float | None = None\n", sn, sn)
			case projection.StrategyTextResidual:
				fmt.Fprintf(&b, "    %s_contains: str = \"\"\n", sn)
			default:
				fmt.Fprintf(&b, "    %s: list[str] = field(default_factory=list)\n", sn)
			}
			continue
		}
		switch f.Col.Strategy {
		case projection.StrategyTimestamp:
			fmt.Fprintf(&b, "    %s_after: str = \"\"\n    %s_before: str = \"\"\n", sn, sn)
		case projection.StrategyShreddedMap:
			fmt.Fprintf(&b, "    %s_keys: list[str] = field(default_factory=list)\n    %s_kv: dict[str, str] = field(default_factory=dict)\n", sn, sn)
		case projection.StrategyEnum:
			if mode, _ := f.Col.Options["mode"].(string); mode == "presence_bit" {
				fmt.Fprintf(&b, "    include_%s: bool = False\n", sn)
			} else {
				fmt.Fprintf(&b, "    %s: list[str] = field(default_factory=list)\n", sn)
			}
		default:
			fmt.Fprintf(&b, "    %s: list[str] = field(default_factory=list)\n", sn)
		}
	}

	b.WriteString("\n\ndef to_expr(flt: Filter) -> Expr:\n    clauses: list[Expr] = []\n")
	childTables := make(map[string][]activeField)
	var childTableOrder []string

	for _, f := range fields {
		sn := toSnake(f.Col.ProtoPath)
		if f.IsChild {
			if _, seen := childTables[f.TableName]; !seen {
				childTableOrder = append(childTableOrder, f.TableName)
			}
			childTables[f.TableName] = append(childTables[f.TableName], f)
			continue
		}
		switch f.Col.Strategy {
		case projection.StrategyTimestamp:
			fmt.Fprintf(&b, "    if flt.%s_after or flt.%s_before:\n", sn, sn)
			fmt.Fprintf(&b, "        clauses.append(RangeExpr(column=%q, lower=parse_iso_us(flt.%s_after) if flt.%s_after else None, lower_inclusive=True, upper=parse_iso_us(flt.%s_before) if flt.%s_before else None, upper_inclusive=False))\n",
				f.Col.ProtoPath, sn, sn, sn, sn)
		case projection.StrategyShreddedMap:
			fmt.Fprintf(&b, "    if flt.%s_keys:\n        clauses.append(MapHasKeyExpr(column=%q, keys=tuple(flt.%s_keys)))\n", sn, f.Col.ProtoPath, sn)
			fmt.Fprintf(&b, "    for k, v in flt.%s_kv.items():\n        clauses.append(MapKVExpr(column=%q, key=k, value=v))\n", sn, f.Col.ProtoPath)
		case projection.StrategyEnum:
			if mode, _ := f.Col.Options["mode"].(string); mode == "presence_bit" {
				fmt.Fprintf(&b, "    if not flt.include_%s:\n        clauses.append(BoolEqExpr(column=%q, value=False))\n", sn, f.Col.ProtoPath)
			} else {
				fmt.Fprintf(&b, "    if flt.%s:\n        clauses.append(ColInExpr(column=%q, values=tuple(flt.%s)))\n", sn, f.Col.ProtoPath, sn)
			}
		default:
			fmt.Fprintf(&b, "    if flt.%s:\n        clauses.append(ColInExpr(column=%q, values=tuple(flt.%s)))\n", sn, f.Col.ProtoPath, sn)
		}
	}

	for _, tblName := range childTableOrder {
		if !strings.Contains(tblName, ":") {
			continue
		}
		repRoot, _, _ := strings.Cut(tblName, ":")
		b.WriteString("    cclauses: list[ChildClause] = []\n")
		for _, cf := range childTables[tblName] {
			sn := toSnake(cf.Col.ProtoPath)
			switch cf.Col.Strategy {
			case projection.StrategyNumeric:
				fmt.Fprintf(&b, "    if flt.%s_min is not None or flt.%s_max is not None:\n", sn, sn)
				fmt.Fprintf(&b, "        cclauses.append(ChildClause(column=%q, op=\"FLOAT_RANGE\", lower=flt.%s_min, lower_inclusive=True, upper=flt.%s_max, upper_inclusive=True))\n", cf.Col.ProtoPath, sn, sn)
			case projection.StrategyTextResidual:
				fmt.Fprintf(&b, "    if flt.%s_contains:\n", sn)
				fmt.Fprintf(&b, "        cclauses.append(ChildClause(column=%q, op=\"SUBSTR\", values=(flt.%s_contains,)))\n", cf.Col.ProtoPath, sn)
			default:
				fmt.Fprintf(&b, "    if flt.%s:\n", sn)
				fmt.Fprintf(&b, "        cclauses.append(ChildClause(column=%q, op=\"IN\", values=tuple(flt.%s)))\n", cf.Col.ProtoPath, sn)
			}
		}
		for _, sf := range childTables[repRoot] {
			sn := toSnake(sf.Col.ProtoPath)
			fmt.Fprintf(&b, "    if cclauses and flt.%s:\n", sn)
			fmt.Fprintf(&b, "        cclauses.append(ChildClause(column=%q, op=\"IN\", values=tuple(flt.%s)))\n", sf.Col.ProtoPath, sn)
		}
		fmt.Fprintf(&b, "    if cclauses:\n        clauses.append(ChildMatchExpr(table=%q, clauses=tuple(cclauses)))\n", tblName)
	}

	b.WriteString("    if not clauses:\n        return match_all()\n    return clauses[0] if len(clauses) == 1 else AndExpr(tuple(clauses))\n\n\n")
	b.WriteString("def search(ds: dict[str, Any], flt: Filter) -> tuple[list[str], float]:\n")
	b.WriteString("    t0 = time.perf_counter()\n    rows, _ = eval_expr(ds, to_expr(flt))\n    ids = extract_uuids(ds, ID_COLUMN, rows) if ID_COLUMN else [str(int(r)) for r in rows]\n    return ids, (time.perf_counter() - t0) * 1e6\n\n\n")
	b.WriteString("def search_aip160(ds: dict[str, Any], filter_str: str) -> tuple[list[str], float]:\n")
	b.WriteString("    t0 = time.perf_counter()\n    rows, _ = eval_expr(ds, compile_aip160(ds, filter_str))\n    ids = extract_uuids(ds, ID_COLUMN, rows) if ID_COLUMN else [str(int(r)) for r in rows]\n    return ids, (time.perf_counter() - t0) * 1e6\n")
	return b.String()
}

func renderPythonCLI(plan projection.CompiledPlan, opts PythonGenOptions, fields []activeField) string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "#!/usr/bin/env python3\n\"\"\"Generated thin stdlib argparse CLI for profile %q (%s).\"\"\"\n\n", plan.Profile, plan.RootShortName)
	b.WriteString("from __future__ import annotations\n\nimport argparse\n\n")
	fmt.Fprintf(&b, "from %s_projection import Filter, load, search, search_aip160\n\n\n", opts.ModuleName)
	b.WriteString("def main() -> None:\n")
	fmt.Fprintf(&b, "    p = argparse.ArgumentParser(description=%q)\n", fmt.Sprintf("Query %s (%s) QPP binary projection", plan.RootShortName, plan.Profile))
	b.WriteString("    p.add_argument(\"--bin\", type=str, default=\"-\", help=\"Path to QPP .bin artifact ('-' for stdin)\")\n")
	b.WriteString("    p.add_argument(\"--filter\", type=str, default=\"\", help=\"AIP-160 filter expression\")\n")
	b.WriteString("    p.add_argument(\"--limit\", type=int, default=10)\n")
	for _, f := range fields {
		if f.IsChild {
			switch f.Col.Strategy {
			case projection.StrategyNumeric:
				fmt.Fprintf(&b, "    p.add_argument(\"--%s-min\", type=float, default=None)\n", f.FlagName)
				fmt.Fprintf(&b, "    p.add_argument(\"--%s-max\", type=float, default=None)\n", f.FlagName)
			case projection.StrategyTextResidual:
				fmt.Fprintf(&b, "    p.add_argument(\"--%s-contains\", type=str, default=\"\")\n", f.FlagName)
			default:
				fmt.Fprintf(&b, "    p.add_argument(\"--%s\", action=\"append\", default=[])\n", f.FlagName)
			}
			continue
		}
		switch f.Col.Strategy {
		case projection.StrategyTimestamp:
			fmt.Fprintf(&b, "    p.add_argument(\"--%s-after\", type=str, default=\"\")\n", f.FlagName)
			fmt.Fprintf(&b, "    p.add_argument(\"--%s-before\", type=str, default=\"\")\n", f.FlagName)
		case projection.StrategyShreddedMap:
			fmt.Fprintf(&b, "    p.add_argument(\"--%s-key\", action=\"append\", default=[])\n", f.FlagName)
			fmt.Fprintf(&b, "    p.add_argument(\"--%s\", action=\"append\", default=[], help=\"key=value\")\n", f.FlagName)
		case projection.StrategyEnum:
			if mode, _ := f.Col.Options["mode"].(string); mode == "presence_bit" {
				fmt.Fprintf(&b, "    p.add_argument(\"--include-%s\", action=\"store_true\")\n", f.FlagName)
			} else {
				fmt.Fprintf(&b, "    p.add_argument(\"--%s\", action=\"append\", default=[])\n", f.FlagName)
			}
		default:
			fmt.Fprintf(&b, "    p.add_argument(\"--%s\", action=\"append\", default=[])\n", f.FlagName)
		}
	}
	b.WriteString("    args = p.parse_args()\n    ds = load(args.bin)\n")
	b.WriteString("    if args.filter.strip():\n        ids, us = search_aip160(ds, args.filter)\n    else:\n")
	b.WriteString("        flt = Filter(\n")
	for _, f := range fields {
		sn := toSnake(f.Col.ProtoPath)
		arg := strings.ReplaceAll(f.FlagName, "-", "_")
		if f.IsChild {
			switch f.Col.Strategy {
			case projection.StrategyNumeric:
				fmt.Fprintf(&b, "            %s_min=args.%s_min,\n            %s_max=args.%s_max,\n", sn, arg, sn, arg)
			case projection.StrategyTextResidual:
				fmt.Fprintf(&b, "            %s_contains=args.%s_contains,\n", sn, arg)
			default:
				fmt.Fprintf(&b, "            %s=args.%s,\n", sn, arg)
			}
			continue
		}
		switch f.Col.Strategy {
		case projection.StrategyTimestamp:
			fmt.Fprintf(&b, "            %s_after=args.%s_after,\n            %s_before=args.%s_before,\n", sn, arg, sn, arg)
		case projection.StrategyShreddedMap:
			fmt.Fprintf(&b, "            %s_keys=args.%s_key,\n            %s_kv=dict(kv.split(\"=\", 1) for kv in args.%s if \"=\" in kv),\n", sn, arg, sn, arg)
		case projection.StrategyEnum:
			if mode, _ := f.Col.Options["mode"].(string); mode == "presence_bit" {
				fmt.Fprintf(&b, "            include_%s=args.include_%s,\n", sn, arg)
			} else {
				fmt.Fprintf(&b, "            %s=args.%s,\n", sn, arg)
			}
		default:
			fmt.Fprintf(&b, "            %s=args.%s,\n", sn, arg)
		}
	}
	b.WriteString("        )\n        ids, us = search(ds, flt)\n")
	b.WriteString("    print(f\"Matched {len(ids)} / {ds['n']} rows in {us:.1f} us (profile={ds['profile']})\")\n")
	b.WriteString("    for oid in ids[: args.limit]:\n        print(f\"  {oid}\")\n\n\n")
	b.WriteString("if __name__ == \"__main__\":\n    main()\n")
	return b.String()
}
