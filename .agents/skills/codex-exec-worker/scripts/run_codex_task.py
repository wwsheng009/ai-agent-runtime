#!/usr/bin/env python3
"""Run one bounded Codex CLI task and return a redacted JSONL summary."""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

if hasattr(sys.stdout, "reconfigure"):
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")
if hasattr(sys.stderr, "reconfigure"):
    sys.stderr.reconfigure(encoding="utf-8", errors="replace")


SECRET_PATTERNS = (
    re.compile(r"-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----"),
    re.compile(r"(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{12,}"),
    re.compile(r"(?i)\bBasic\s+[A-Za-z0-9+/=]{12,}"),
    re.compile(r"\bsk-[A-Za-z0-9_-]{20,}\b"),
    re.compile(r"\bgithub_pat_[A-Za-z0-9_]{20,}\b"),
    re.compile(r"\bgh[pousr]_[A-Za-z0-9]{20,}\b"),
    re.compile(r"(?i)\b[A-Z0-9_]*(?:api[_-]?key|access[_-]?token|refresh[_-]?token|password|client[_-]?secret)\b\s*[:=]\s*['\"]?[^\s,'\"]{8,}"),
    re.compile(r"(?i)\bhttps?://[^\s/@:]+:[^\s/@]+@[^\s]+"),
    re.compile(r"\bAKIA[0-9A-Z]{16}\b"),
)


def decode_cli_bytes(value: bytes) -> str:
    decoded = value.decode("utf-8", errors="replace")
    if "\ufffd" in decoded and os.name == "nt":
        return value.decode("mbcs", errors="replace")
    return decoded


def redact(text: str) -> str:
    for pattern in SECRET_PATTERNS:
        text = pattern.sub("[REDACTED]", text)
    return text


def contains_secret(text: str) -> bool:
    return any(pattern.search(text) for pattern in SECRET_PATTERNS)


def load_limit_prompt(cwd: Path) -> str | None:
    """Load an optional root LIMIT.md (case-insensitive filename)."""
    matches = [path for path in cwd.iterdir() if path.is_file() and path.name.casefold() == "limit.md"]
    if len(matches) > 1:
        raise RuntimeError("multiple case-insensitive LIMIT.md files found in task root")
    if not matches:
        return None
    return matches[0].read_text(encoding="utf-8")


def codex_command() -> list[str]:
    path = shutil.which("codex")
    if not path:
        raise RuntimeError("Codex CLI was not found on PATH")
    if os.name == "nt" and Path(path).suffix.lower() in {".ps1", ".cmd"}:
        # Launch the npm-installed JavaScript entry directly. PowerShell 5 and cmd shims
        # can reinterpret CLI flags such as --json when they are started through Popen.
        node = shutil.which("node")
        if not node:
            raise RuntimeError("Node.js was not found to launch the Codex CLI")
        entry = Path(path).parent / "node_modules" / "@openai" / "codex" / "bin" / "codex.js"
        if not entry.is_file():
            raise RuntimeError("The Codex CLI JavaScript entry was not found beside its npm shim")
        return [node, str(entry)]
    return [path]


def summarize_events(path: Path) -> tuple[dict[str, int], bool, str | None]:
    counts: dict[str, int] = {}
    malformed = False
    final_text = None
    with path.open("r", encoding="utf-8", errors="replace") as stream:
        for line in stream:
            if not line.strip():
                continue
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                malformed = True
                continue
            if not isinstance(event, dict):
                malformed = True
                continue
            kind = event.get("type")
            if isinstance(kind, str):
                counts[kind] = counts.get(kind, 0) + 1
                item = event.get("item")
                if kind == "item.completed" and isinstance(item, dict):
                    if item.get("type") == "agent_message":
                        value = item.get("text")
                        if isinstance(value, str):
                            final_text = value
    return counts, malformed, final_text


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cwd", type=Path, help="Codex working directory")
    parser.add_argument("--prompt-file", type=Path, help="UTF-8 task prompt file")
    parser.add_argument("--sandbox", choices=("read-only", "workspace-write"), default="read-only")
    parser.add_argument("--approvals-reviewer", choices=("user", "auto-review", "auto_review"), default="auto-review")
    parser.add_argument("--yolo", action="store_true", help="Bypass Codex approvals and sandbox checks for this worker run")
    parser.add_argument("--worktree", action="store_true", help="Use an isolated managed Git worktree")
    parser.add_argument("--model", help="Optional Codex model name")
    parser.add_argument("--effort", choices=("low", "medium", "high", "xhigh"))
    parser.add_argument("--timeout", type=int, default=1800, help="Timeout in seconds (default: 1800)")
    parser.add_argument("--max-final-chars", type=int, default=12000)
    parser.add_argument("--self-test", action="store_true", help="Check redaction and JSONL handling without launching Codex")
    args = parser.parse_args()
    if args.timeout < 1 or args.max_final_chars < 1:
        parser.error("--timeout and --max-final-chars must be positive")
    return args


def self_test() -> int:
    sample = 'Authorization: Bearer abcdefghijklmnop1234 api_key="sk-abcdefghijklmnopqrstuvwxyz"'
    cleaned = redact(sample)
    assert "abcdefghijklmnop1234" not in cleaned
    assert "sk-abcdefghijklmnopqrstuvwxyz" not in cleaned
    assert contains_secret(sample)
    assert not contains_secret("Implement a parser and add focused tests.")
    if os.name == "nt":
        localized = "验证中文".encode("mbcs")
        assert decode_cli_bytes(localized) == "验证中文"
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        (root / "LiMiT.md").write_text("additional constraint", encoding="utf-8")
        assert load_limit_prompt(root) == "additional constraint"
        fixture = root / "events.jsonl"
        fixture.write_text(
            '{"type":"thread.started"}\n'
            '{"type":"item.completed","item":{"type":"agent_message","text":"done"}}\n'
            '{"type":"turn.completed"}\n',
            encoding="utf-8",
        )
        counts, malformed, final_text = summarize_events(fixture)
        assert counts == {"thread.started": 1, "item.completed": 1, "turn.completed": 1}
        assert final_text == "done"
        assert not malformed
    print("self-test passed: credential detection, redaction, and JSONL summary")
    return 0


def main() -> int:
    args = parse_args()
    if args.self_test:
        return self_test()
    if not args.cwd or not args.prompt_file:
        print("error: --cwd and --prompt-file are required", file=sys.stderr)
        return 2

    cwd = args.cwd.resolve()
    prompt_path = args.prompt_file.resolve()
    if not cwd.is_dir():
        print("error: --cwd must be an existing directory", file=sys.stderr)
        return 2
    try:
        prompt = prompt_path.read_text(encoding="utf-8")
        limit_prompt = load_limit_prompt(cwd)
    except OSError as error:
        print(f"error: cannot read prompt file ({error.__class__.__name__})", file=sys.stderr)
        return 2
    except RuntimeError as error:
        print(f"error: {error}", file=sys.stderr)
        return 2
    if limit_prompt:
        prompt += "\n\n--- Repository LIMIT.md additional constraints ---\n" + limit_prompt
    if contains_secret(prompt):
        print("error: prompt appears to contain a credential; replace it with a placeholder", file=sys.stderr)
        return 2

    command = codex_command() + ["exec", "--json", "-C", str(cwd)]
    if not args.worktree:
        command.append("--ephemeral")
    if args.yolo:
        command.append("--dangerously-bypass-approvals-and-sandbox")
    else:
        command.extend((
            "--sandbox", args.sandbox,
            "--approvals-reviewer", args.approvals_reviewer,
        ))
    if args.worktree:
        command.append("--worktree")
    if args.model:
        command.extend(("--model", args.model))
    if args.effort:
        command.extend(("--effort", args.effort))
    command.append("-")

    with tempfile.TemporaryDirectory(prefix="codex-exec-worker-") as temp_dir:
        output_path = Path(temp_dir) / "events.jsonl"
        try:
            completed = subprocess.run(
                command,
                cwd=temp_dir,
                input=prompt.encode("utf-8"),
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                timeout=args.timeout,
                creationflags=subprocess.CREATE_NEW_PROCESS_GROUP if os.name == "nt" else 0,
            )
        except subprocess.TimeoutExpired:
            print(f"error: Codex task timed out after {args.timeout} seconds", file=sys.stderr)
            return 124
        except OSError as error:
            print(f"error: could not launch Codex ({error.__class__.__name__})", file=sys.stderr)
            return 127
        output_path.write_text(decode_cli_bytes(completed.stdout), encoding="utf-8")
        counts, malformed, final_text = summarize_events(output_path)
        stderr_text = decode_cli_bytes(completed.stderr)

        print(f"codex_exit_code={completed.returncode}")
        print("events=" + json.dumps(counts, sort_keys=True))
        if malformed:
            print("warning=one or more malformed JSONL records were omitted")
        if stderr_text.strip():
            safe_stderr = redact(stderr_text).strip()
            print("stderr=" + safe_stderr[:2000])
        if final_text:
            final_text = redact(final_text)
            print("final_answer_begin")
            print(final_text[:args.max_final_chars])
            if len(final_text) > args.max_final_chars:
                print("[final answer truncated]")
            print("final_answer_end")
        else:
            print("warning=Codex did not write a final answer")
        return completed.returncode


if __name__ == "__main__":
    raise SystemExit(main())
