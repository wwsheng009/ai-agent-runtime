import json
from pathlib import Path
import tempfile
import unittest

import codex_ws_report


class WebSocketReportTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def event(self, seq, name, key="main", **fields):
        phase = "request" if name == "request" else "transport"
        record = dict(sequence=seq, phase=phase, protocol="codex", transport="websocket",
                      provider_request_id="private-" + key, transport_event=name,
                      llm_request_id="private-llm", logical_turn_id="private-turn",
                      body_preview="private-prompt", url="private-endpoint")
        record.update(fields)
        path = self.root / f"{seq:03d}_{phase}_provider_wrapper.json"
        path.write_text(json.dumps(record), encoding="utf-8")

    def test_interleaved_attempts_and_prewarm(self):
        self.event(997, "request", body_bytes=900, request_metadata={"prompt_cache_epoch": 3})
        self.event(998, "attempt", transport_reason="initial", transport_prewarm=True)
        self.event(999, "handshake_succeeded")
        self.event(1000, "write_succeeded", transport_prewarm=True, has_previous_id=False)
        self.event(1001, "completed")
        self.event(1002, "reused")
        self.event(1003, "incremental")
        self.event(1004, "request", "title", request_metadata={"internal_operation": "thread_title"})
        self.event(1005, "write_succeeded", "title")
        self.event(1006, "write_succeeded", has_previous_id=True,
                   transport_reason="incremental", transport_frame_bytes=200)
        self.event(1007, "completed", "title")
        self.event(1008, "completed", transport_reason="output_conflict")
        self.event(1009, "request", "summary", request_metadata={"internal_operation": "compact"})
        self.event(1010, "write_succeeded", "summary", transport_frame_bytes=500)
        self.event(1011, "completed", "summary")
        report = codex_ws_report.inspect(self.root)
        self.assertNotIn("private-", json.dumps(report))
        self.assertEqual([w["kind"] for w in report["writes"]],
                         ["prewarm", "thread_title", "business", "compact"])
        self.assertEqual(report["counts"]["upgrades"], 1)
        self.assertEqual(report["counts"]["business_incremental_writes"], 1)
        self.assertEqual(report["counts"]["business_frame_bytes"], 200)
        row = report["writes"][2]
        self.assertEqual((row["request"], row["template_bytes"], row["epoch"]), (997, 900, 3))
        self.assertEqual((row["dial"], row["terminal_reason"]), ("reused", "output_conflict"))

    def test_recovery_keeps_both_writes_and_does_not_infer_http(self):
        self.event(1, "request", method="POST")
        self.event(2, "incremental")
        self.event(3, "write_succeeded", has_previous_id=True, transport_reason="incremental")
        self.event(4, "failed")
        self.event(5, "attempt", transport_reason="peer_closed")
        self.event(6, "write_succeeded", has_previous_id=False, transport_reason="no_baseline")
        self.event(7, "completed")
        report = codex_ws_report.inspect(self.root)
        self.assertEqual(report["counts"].get("http_selected", 0), 0)
        self.assertEqual(report["counts"]["business_incremental_writes"], 1)
        first, second = report["writes"]
        self.assertEqual(first["terminal"], "failed")
        self.assertFalse(second["previous"])
        self.assertFalse(second["incremental_event"])
        self.assertEqual(second["dial"], "peer_closed")

    def test_partial_legacy_and_explicit_writes(self):
        self.event(2, "write_succeeded", "orphan", transport_reason="private-reason")
        self.event(3, "request")
        self.event(4, "write_succeeded")
        self.event(5, "request")
        self.event(6, "write_succeeded", transport_reason="explicit", has_previous_id=True)
        self.event(7, "request")
        self.event(8, "write_succeeded", transport_reason="incremental", has_previous_id=True)
        self.event(9, "selected", transport="http")
        (self.root / "010_transport_test.json").write_text("{", encoding="utf-8")
        report = codex_ws_report.inspect(self.root)
        self.assertNotIn("private-", json.dumps(report))
        self.assertIsNone(report["writes"][1]["previous"])
        counts = report["counts"]
        self.assertEqual(counts["unknown_writes"], 1)
        self.assertEqual(counts["business_missing_previous_flag"], 1)
        self.assertEqual(counts.get("business_incremental_writes", 0), 0)
        self.assertEqual(counts["incomplete_incremental_evidence"], 1)
        self.assertEqual(counts["http_selected"], 1)
        self.assertEqual(counts["unreadable_files"], 1)


if __name__ == "__main__":
    unittest.main()
