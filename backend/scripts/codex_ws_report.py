"""Summarize retained aicli HTTP artifacts locally. Never print payloads or IDs."""

import argparse
from collections import Counter
import json
from pathlib import Path
import re

# Never copy free-form strings from an artifact into the report.
REASONS = set("""
initial single_use route_changed route_retired capacity_evicted idle_timeout
peer_closed unexpected_eof unowned_event read_error not_reusable disabled
unsupported_input unsupported_properties snapshot_limit no_baseline window_changed
properties_changed input_shortened input_changed output_changed incremental
explicit prewarm output_conflict output_unverified
""".split())


def reason(event):
    value = event.get("transport_reason")
    return value if isinstance(value, str) and value in REASONS else "unknown"


def number(value):
    return value if type(value) is int and value >= 0 else None


def request_info(event):
    meta = event.get("request_metadata")
    if not isinstance(meta, dict):
        meta = {}
    operation = meta.get("internal_operation")
    if operation:
        kind = operation if operation in ("compact", "thread_title") else "internal"
    elif event.get("logical_turn_id") and event.get("llm_request_id"):
        kind = "business"
    else:
        kind = "unknown"
    return dict(kind=kind, request=number(event.get("sequence")),
                epoch=number(meta.get("prompt_cache_epoch")),
                template_bytes=number(event.get("body_bytes")))


def inspect(directory):
    counts = Counter(upgrades=0, prewarm_writes=0, business_writes=0,
                     business_incremental_writes=0, http_selected=0)
    rows = []
    pending = {}
    # A response can reuse its request's number. Only read transport and
    # request records, in numeric order across 999 -> 1000.
    paths = []
    for path in directory.glob("*.json"):
        match = re.match(r"^([0-9]+)_(?:transport|request)_", path.name)
        if match:
            paths.append((int(match[1]), path))
    for _, path in sorted(paths):
        try:
            event = json.loads(path.read_bytes())
        except (OSError, ValueError):
            counts["unreadable_files"] += 1
            continue
        if not isinstance(event, dict) or event.get("protocol") != "codex":
            continue
        # An attempt can include both a prewarm and a business write, or
        # a rejected continuation followed by a full retry. Keep each write.
        key = event.get("provider_request_id") or event.get("retry_attempt_id")
        state = pending.setdefault(key, {}) if isinstance(key, str) and key else {}
        if event.get("phase") == "request":
            state.clear()
            state["info"] = request_info(event)
            continue
        if event.get("phase") != "transport":
            continue
        name = event.get("transport_event")
        if event.get("transport") == "http" and name == "selected":
            counts["http_selected"] += 1
        if event.get("transport") != "websocket":
            continue
        if name == "attempt":
            counts["attempts"] += 1
            state["dial"] = reason(event)
            state.pop("planned", None)
        elif name == "handshake_succeeded":
            counts["upgrades"] += 1
        elif name == "reused":
            state["dial"] = "reused"
            state.pop("planned", None)
        elif name == "incremental":
            state["planned"] = True
        elif name == "write_succeeded":
            row = dict(state.get("info", {"kind": "unknown"}))
            if event.get("transport_prewarm"):
                row = {"kind": "prewarm"}
            previous = event.get("has_previous_id")
            row.update(write=number(event.get("sequence")), dial=state.pop("dial", "unknown"),
                       reason=reason(event), frame_bytes=number(event.get("transport_frame_bytes")),
                       previous=previous if type(previous) is bool else None,
                       incremental_event=state.pop("planned", False), terminal="unknown")
            rows.append(row)
            state["open"] = row
        elif name in ("completed", "failed", "closed", "cancelled"):
            row = state.pop("open", None)
            if row is not None:
                row["terminal"] = name
                if event.get("transport_reason"):
                    row["terminal_reason"] = reason(event)

    for row in rows:
        counts[row["kind"] + "_writes"] += 1
        if row["kind"] == "business":
            signals = (row["previous"] is True, row["reason"] == "incremental",
                       row["incremental_event"])
            if all(signals):
                counts["business_incremental_writes"] += 1
            elif row["reason"] == "incremental" or row["incremental_event"]:
                counts["incomplete_incremental_evidence"] += 1
            if row["previous"] is None:
                counts["business_missing_previous_flag"] += 1
            counts["business_frame_bytes"] += row["frame_bytes"] or 0
    return {"counts": dict(counts), "writes": rows}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path, help="session http_artifact_dir")
    args = parser.parse_args()
    if not args.directory.is_dir():
        parser.error("HTTP artifact directory not found")
    print(json.dumps(inspect(args.directory), indent=2))
