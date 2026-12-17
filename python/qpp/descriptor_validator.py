#!/usr/bin/env python3
"""Experiment 05: Fail-closed FileDescriptorSet walker & ADR-0003 sidecar manifest validator (FC-1).

Walks every reachable field of a protobuf root message in a compiled FileDescriptorSet
and enforces that EVERY field has an explicit ADR-0003 EncodingStrategy in the sidecar
manifest (or is explicitly covered by a parent message tagged IGNORED / presence_bit).

Usage:
  uv run --with protobuf --with numpy python3 experiments/05-generic-proto-encoder/descriptor_validator.py \
    --descriptor .agents/schema/descriptor_set.pb \
    --manifest experiments/05-generic-proto-encoder/manifests/search_parity.json
"""

from __future__ import annotations

import argparse
import json
import sys
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from google.protobuf import descriptor_pb2 as dp

from codec_registry import BIJECTIVE_REGISTRY, STRATEGY_BY_NAME, EncodingStrategy

WELL_KNOWN_LEAF_MESSAGES = {
    ".google.protobuf.Timestamp",
    ".google.type.Date",
    ".google.protobuf.Struct",
    ".google.protobuf.Value",
    ".google.protobuf.FieldMask",
    ".google.protobuf.StringValue",
}

FIELD_TYPE_MESSAGE = dp.FieldDescriptorProto.TYPE_MESSAGE
FIELD_LABEL_REPEATED = dp.FieldDescriptorProto.LABEL_REPEATED


class ManifestValidationError(ValueError):
    """Raised when a sidecar manifest fails ADR-0003 fail-closed coverage checks."""


@dataclass(frozen=True)
class ColumnSpec:
    proto_path: str
    json_path: tuple[str, ...]
    strategy: EncodingStrategy
    options: dict[str, Any] = field(default_factory=dict)
    repeated_root: str | None = None
    repeated_json_key: str | None = None
    oneof_branch: str | None = None
    oneof_branch_json: str | None = None
    is_map: bool = False


@dataclass(frozen=True)
class CompiledPlan:
    profile: str
    root_message_short: str
    columns: list[ColumnSpec]
    derived_paths: list[str]
    ignored_paths: list[str]
    visited_proto_fields: int


def _index_messages(fds: dp.FileDescriptorSet) -> dict[str, dp.DescriptorProto]:
    msgs: dict[str, dp.DescriptorProto] = {}

    def _register(pkg: str, msg: dp.DescriptorProto, prefix: str = "") -> None:
        full = f".{pkg}.{prefix}{msg.name}" if pkg else f".{prefix}{msg.name}"
        msgs[full] = msg
        for nested in msg.nested_type:
            _register(pkg, nested, f"{prefix}{msg.name}.")

    for fdesc in fds.file:
        for msg in fdesc.message_type:
            _register(fdesc.package, msg)
    return msgs


def _resolve_root(msgs: dict[str, dp.DescriptorProto], root_message: str) -> str:
    if root_message in msgs:
        return root_message
    if f".{root_message}" in msgs:
        return f".{root_message}"
    suffix = f".{root_message.lstrip('.')}"
    matches = [k for k in msgs if k.endswith(suffix)]
    if len(matches) == 1:
        return matches[0]
    if len(matches) > 1:
        # Prefer v2 canonical message if multiple versions exist in the same BSR image
        v2 = [m for m in matches if ".v2." in m]
        if len(v2) == 1:
            return v2[0]
        raise ManifestValidationError(
            f"Ambiguous root_message {root_message!r}: matched {len(matches)} messages"
        )
    raise ManifestValidationError(f"root_message {root_message!r} not found in FileDescriptorSet")


def _parse_strategy(path: str, entry: dict[str, Any]) -> EncodingStrategy:
    raw = entry.get("strategy")
    if not isinstance(raw, str) or raw not in STRATEGY_BY_NAME:
        raise ManifestValidationError(
            f"Field {path!r} has invalid strategy {raw!r}; expected one of "
            f"{[s.name for s in EncodingStrategy if s != EncodingStrategy.ENCODING_UNSPECIFIED]}"
        )
    strat = STRATEGY_BY_NAME[raw]
    if strat == EncodingStrategy.ENCODING_UNSPECIFIED:
        raise ManifestValidationError(
            f"Field {path!r} uses ENCODING_UNSPECIFIED (forbidden by ADR-0003 fail-closed policy)"
        )
    return strat


def validate_and_compile(
    descriptor_path: Path, manifest_path: Path, root_override: str | None = None
) -> CompiledPlan:
    """Validate a sidecar manifest against a FileDescriptorSet (fail-closed) and emit a CompiledPlan."""
    fds = dp.FileDescriptorSet()
    fds.ParseFromString(descriptor_path.read_bytes())
    msgs = _index_messages(fds)

    manifest = json.loads(manifest_path.read_text())
    profile = manifest.get("profile")
    root_name = root_override or manifest.get("root_message")
    field_map: dict[str, dict[str, Any]] = manifest.get("fields", {})
    if not profile or not root_name or not isinstance(field_map, dict):
        raise ManifestValidationError("Manifest must define 'profile', 'root_message', and 'fields'")

    root_full = _resolve_root(msgs, root_name)

    untagged: list[str] = []
    errors: list[str] = []
    used_manifest_keys: set[str] = set()
    columns: list[ColumnSpec] = []
    derived_paths: list[str] = []
    ignored_paths: list[str] = []
    visited_fields = 0

    def _walk(
        msg_full: str,
        proto_prefix: str,
        json_prefix: tuple[str, ...],
        seen: frozenset[str],
        repeated_root: str | None,
        repeated_json_key: str | None,
        oneof_branch: str | None,
        oneof_branch_json: str | None,
    ) -> None:
        nonlocal visited_fields
        msg = msgs[msg_full]
        for f in msg.field:
            visited_fields += 1
            fpath = f"{proto_prefix}.{f.name}" if proto_prefix else f.name
            jname = f.json_name or f.name
            jpath = (*json_prefix, jname)

            is_msg = f.type == FIELD_TYPE_MESSAGE
            sub_msg = msgs.get(f.type_name) if is_msg else None
            is_map = bool(sub_msg is not None and sub_msg.options.map_entry)
            is_wkt = is_msg and f.type_name in WELL_KNOWN_LEAF_MESSAGES
            is_recursive = is_msg and f.type_name in seen
            is_repeated = (f.label == FIELD_LABEL_REPEATED) and not is_map
            in_oneof = f.HasField("oneof_index") and not getattr(f, "proto3_optional", False)

            cur_rep_root = repeated_root
            cur_rep_json = repeated_json_key
            if is_repeated and cur_rep_root is None:
                cur_rep_root = fpath
                cur_rep_json = jname

            cur_oneof = oneof_branch
            cur_oneof_json = oneof_branch_json
            if repeated_root is not None and cur_oneof is None and is_msg and not is_wkt and not is_map:
                cur_oneof = f.name
                cur_oneof_json = jname

            entry = field_map.get(fpath)
            if entry is not None:
                used_manifest_keys.add(fpath)
                try:
                    strat = _parse_strategy(fpath, entry)
                except ManifestValidationError as exc:
                    errors.append(str(exc))
                    continue

                if strat == EncodingStrategy.IGNORED:
                    ignored_paths.append(fpath)
                    continue
                if strat == EncodingStrategy.DERIVED:
                    derived_paths.append(fpath)
                    continue

                opts = {k: v for k, v in entry.items() if k != "strategy"}
                if strat == EncodingStrategy.BIJECTIVE:
                    codec_name = opts.get("codec")
                    if not codec_name or codec_name not in BIJECTIVE_REGISTRY:
                        errors.append(
                            f"Field {fpath!r} requires registered BIJECTIVE codec, got {codec_name!r}"
                        )
                        continue

                # Presence-bit mode on an optional message field covers its entire subtree
                if is_msg and not is_wkt and not is_map:
                    if strat == EncodingStrategy.ENUM and opts.get("mode") == "presence_bit":
                        columns.append(
                            ColumnSpec(
                                proto_path=fpath,
                                json_path=jpath,
                                strategy=strat,
                                options=opts,
                                repeated_root=cur_rep_root,
                                repeated_json_key=cur_rep_json,
                                oneof_branch=cur_oneof,
                                oneof_branch_json=cur_oneof_json,
                                is_map=False,
                            )
                        )
                        continue
                    errors.append(
                        f"Message field {fpath!r} cannot use leaf strategy {strat.name} "
                        "(tag its leaf subfields, use IGNORED, or use ENUM with mode='presence_bit')"
                    )
                    continue

                if is_map and strat != EncodingStrategy.SHREDDED_MAP:
                    errors.append(
                        f"Map field {fpath!r} must use SHREDDED_MAP or IGNORED, got {strat.name}"
                    )
                    continue

                columns.append(
                    ColumnSpec(
                        proto_path=fpath,
                        json_path=jpath,
                        strategy=strat,
                        options=opts,
                        repeated_root=cur_rep_root,
                        repeated_json_key=cur_rep_json,
                        oneof_branch=cur_oneof,
                        oneof_branch_json=cur_oneof_json,
                        is_map=is_map,
                    )
                )
                continue

            # Not explicitly tagged in manifest: recurse only into non-WKT, non-map sub-messages
            if is_msg and not is_wkt and not is_map and not is_recursive and sub_msg is not None:
                _walk(
                    f.type_name,
                    fpath,
                    jpath,
                    seen | {msg_full},
                    cur_rep_root,
                    cur_rep_json,
                    cur_oneof,
                    cur_oneof_json,
                )
            else:
                untagged.append(fpath)

    _walk(root_full, "", (), frozenset(), None, None, None, None)

    stale_keys = sorted(set(field_map.keys()) - used_manifest_keys)
    if stale_keys:
        errors.append(f"Manifest contains unknown/unreachable proto paths: {stale_keys}")
    if untagged:
        errors.append(
            f"Fail-closed violation: {len(untagged)} proto field(s) lack an explicit "
            f"ADR-0003 EncodingStrategy: {untagged[:10]}"
            + (f" ... (+{len(untagged) - 10} more)" if len(untagged) > 10 else "")
        )
    if errors:
        raise ManifestValidationError("\n".join(errors))

    return CompiledPlan(
        profile=profile,
        root_message_short=root_full.split(".")[-1],
        columns=columns,
        derived_paths=derived_paths,
        ignored_paths=ignored_paths,
        visited_proto_fields=visited_fields,
    )


def main() -> None:
    parser = argparse.ArgumentParser(
        description="Experiment 05: Fail-closed FileDescriptorSet + ADR-0003 manifest validator"
    )
    parser.add_argument("--descriptor", required=True, type=Path, help="Path to FileDescriptorSet (.pb)")
    parser.add_argument("--manifest", required=True, type=Path, help="Path to sidecar manifest (.json)")
    parser.add_argument("--root", default=None, help="Optional root message override")
    args = parser.parse_args()

    try:
        plan = validate_and_compile(args.descriptor, args.manifest, root_override=args.root)
    except ManifestValidationError as exc:
        print(f"VALIDATION FAILED:\n{exc}", file=sys.stderr)
        sys.exit(1)

    print(
        f"OK: profile={plan.profile} root={plan.root_message_short} "
        f"visited={plan.visited_proto_fields} active_cols={len(plan.columns)} "
        f"derived={len(plan.derived_paths)} ignored={len(plan.ignored_paths)}"
    )


if __name__ == "__main__":
    main()
