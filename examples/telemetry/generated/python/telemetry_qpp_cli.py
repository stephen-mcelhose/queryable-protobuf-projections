#!/usr/bin/env python3
"""Generated thin stdlib argparse CLI for profile "telemetry_demo" (TelemetryEvent)."""

from __future__ import annotations

import argparse
from pathlib import Path

from telemetry_qpp_projection import Filter, load, search, search_aip160


def main() -> None:
    p = argparse.ArgumentParser(description="Query TelemetryEvent (telemetry_demo) QPP binary projection")
    p.add_argument("--bin", type=Path, required=True, help="Path to QPP .bin artifact")
    p.add_argument("--filter", type=str, default="", help="AIP-160 filter expression")
    p.add_argument("--limit", type=int, default=10)
    p.add_argument("--event-id", action="append", default=[])
    p.add_argument("--batch-group", action="append", default=[])
    p.add_argument("--group-instance", action="append", default=[])
    p.add_argument("--entity-source", action="append", default=[])
    p.add_argument("--entity-id", action="append", default=[])
    p.add_argument("--recorded-at-after", type=str, default="")
    p.add_argument("--recorded-at-before", type=str, default="")
    p.add_argument("--include-deleted", action="store_true")
    p.add_argument("--annotations-key", action="append", default=[])
    p.add_argument("--annotations", action="append", default=[], help="key=value")
    p.add_argument("--readings-metric-code", action="append", default=[])
    p.add_argument("--readings-numeric-value-min", type=float, default=None)
    p.add_argument("--readings-numeric-value-max", type=float, default=None)
    p.add_argument("--readings-categorical-label", action="append", default=[])
    p.add_argument("--readings-text-note-contains", type=str, default="")
    args = p.parse_args()
    ds = load(args.bin)
    if args.filter.strip():
        ids, us = search_aip160(ds, args.filter)
    else:
        flt = Filter(
            event_id=args.event_id,
            batch_group=args.batch_group,
            group_instance=args.group_instance,
            entity_source=args.entity_source,
            entity_id=args.entity_id,
            recorded_at_after=args.recorded_at_after,
            recorded_at_before=args.recorded_at_before,
            include_deleted=args.include_deleted,
            annotations_keys=args.annotations_key,
            annotations_kv=dict(kv.split("=", 1) for kv in args.annotations if "=" in kv),
            readings_metric_code=args.readings_metric_code,
            readings_numeric_value_min=args.readings_numeric_value_min,
            readings_numeric_value_max=args.readings_numeric_value_max,
            readings_categorical_label=args.readings_categorical_label,
            readings_text_note_contains=args.readings_text_note_contains,
        )
        ids, us = search(ds, flt)
    print(f"Matched {len(ids)} / {ds['n']} rows in {us:.1f} us (profile={ds['profile']})")
    for oid in ids[: args.limit]:
        print(f"  {oid}")


if __name__ == "__main__":
    main()
