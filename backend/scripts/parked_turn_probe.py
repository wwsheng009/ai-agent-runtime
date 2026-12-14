"""Read-only, independent observations. Never opens the runtime's migrating stores."""
import argparse
from contextlib import closing, contextmanager
import json
from pathlib import Path
import sqlite3
import time


@contextmanager
def reader(path):
    uri = Path(path).resolve(strict=True).as_uri() + "?mode=ro"
    with closing(sqlite3.connect(uri, uri=True, timeout=2)) as db:
        db.execute("PRAGMA query_only=1")
        if db.execute("PRAGMA query_only").fetchone() != (1,):
            raise RuntimeError("query_only not enforced")
        deadline = time.monotonic() + 5
        db.set_progress_handler(lambda: int(time.monotonic() > deadline), 1000)
        db.row_factory = sqlite3.Row
        yield db


def probe(path, query, args, unavailable, missing="empty_result"):
    try:
        with reader(path) as db:
            row = db.execute(query, args).fetchone()
            if row is None:
                return {"code": missing}
            return {"code": "ok", **dict(row)}
    except (OSError, ValueError, RuntimeError, sqlite3.Error) as exc:
        code = getattr(exc, "sqlite_errorname", "")
        if code in ("SQLITE_INTERRUPT", "SQLITE_BUSY", "SQLITE_LOCKED"):
            return {"code": "query_timeout", "source": unavailable, "error": code}
        return {"code": unavailable, "error": str(exc)}


def inspect(runtime, history, leases, session, turn, episode):
    if not all(x and x.strip() for x in (session, turn, episode)):
        return {"code": "invalid_identity"}
    state = probe(runtime, """SELECT status, current_turn_id, current_episode_id,
        finalized_turn_id, finalized_episode_id, turn_phase
        FROM session_runtime_state WHERE session_id=?""",
                  (session,), "runtime_state_unavailable", "session_not_found")
    if state["code"] == "ok":
        current = (state["current_turn_id"], state["current_episode_id"])
        finalized = (state["finalized_turn_id"], state["finalized_episode_id"])
        if (current if all(current) else finalized) != (turn, episode):
            state["code"] = "identity_conflict"
    messages = probe(history, """SELECT min(seq) AS first_seq, max(seq) AS last_seq,
        count(*) AS rows_read, count(distinct seq) AS distinct_seqs
        FROM session_messages WHERE session_id=? AND turn_id=? HAVING count(*)>0""",
                     (session, turn), "canonical_history_unavailable")
    if messages["code"] == "ok":
        if messages["rows_read"] != messages["distinct_seqs"]:
            messages["code"] = "canonical_duplicate_sequence"
        elif messages["last_seq"] - messages["first_seq"] + 1 != messages["rows_read"]:
            messages["code"] = "canonical_sequence_gap"
    lease = probe(leases, """SELECT owner_id, expires_at FROM session_actor_leases
        WHERE session_id=?""", (session,), "lease_state_unavailable")
    return {"runtime": state, "history": messages, "lease": lease}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("runtime", "history", "leases", "session", "turn", "episode"):
        parser.add_argument("--" + name, required=True)
    result = inspect(**vars(parser.parse_args()))
    print(json.dumps(result, indent=2))
    raise SystemExit(int(any(result.get(k, {}).get("code") != "ok"
                             for k in ("runtime", "history"))
                         or result["lease"]["code"] not in ("ok", "empty_result")))
