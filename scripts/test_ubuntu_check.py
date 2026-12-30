import json
from pathlib import Path
import tempfile
import unittest
import zipfile

import ubuntu_check as lab


class DiagnosticTests(unittest.TestCase):
    def setUp(self):
        self.events = [
            dict(kind="recording_started", ms=100),
            dict(kind="recording_stopped", ms=3100),
            dict(kind="injection_started", window_id=1, ms=3180),
            dict(kind="transcription_finished", text_len=4, ms=3190),
            dict(kind="paste", editor="A", ms=3500),
            dict(kind="injection_finished", window_id=1, ms=4200),
            dict(kind="window_finished", window_id=1, outcome="input_complete", ms=4200),
            dict(kind="done", ms=4210),
        ]
        self.state = dict(state="idle", window_count=1, finished_windows=1,
                          failed_windows=0, pending_asr=0, pending_input=0)
        self.stats = dict(frames=48000, callbacks=100, lost_samples=0, unread_samples=0)
        self.sizes = {"A": len("да ".encode()), "B": 0}

    def result(self, stage="short", clipboard=True, mic=False):
        return lab.evaluate(stage, self.events, self.state, self.stats, self.sizes,
                            "A", clipboard, 60, mic)

    def test_byte_counts_and_delays(self):
        result = self.result()
        self.assertEqual(result["result"], "PASS")
        self.assertEqual(result["last_paste_relative_to_stop_ms"], 400)
        self.assertEqual(result["stop_to_terminal_ms"], 1110)
        self.assertEqual(result["paste_worker_p95_ms"], 1020)

    def test_service_success_without_visible_paste(self):
        self.events.pop(4)
        self.sizes["A"] = 0
        self.assertIn("paste_mismatch", self.result()["issues"])

    def test_actual_focus_switch_required_before_paste(self):
        self.assertEqual(self.result("switch")["result"], "INCOMPLETE")
        self.events.insert(1, dict(kind="focus", ms=1000, editor="B"))
        self.assertEqual(self.result("switch")["result"], "PASS")
        self.sizes["B"] = 1
        self.assertIn("wrong_window", self.result("switch")["issues"])

    def test_clipboard_must_retain_replacement(self):
        self.assertIn("clipboard", self.result("clipboard")["issues"])
        self.events.insert(5, dict(kind="replacement", ms=3510))
        self.assertEqual(self.result("clipboard")["result"], "PASS")
        self.assertIn("clipboard", self.result("clipboard", False)["issues"])

    def test_failures_even_with_done(self):
        self.stats.update(lost_samples=1600, frames=0, callbacks=0)
        self.events.insert(7, dict(self.events[6]))
        self.state["pending_asr"] = 1
        self.assertTrue({"event_accounting", "audio_overflow", "no_mic_frames", "session_failed"}
                        .issubset(self.result()["issues"]))

    def test_mic_only_and_sparse_run(self):
        self.events.pop(4)
        self.sizes.clear()
        self.assertEqual(self.result(mic=True)["result"], "PASS")
        self.assertIn("early_stop", self.result("long", mic=True)["issues"])
        for event in self.events[1:]:
            event["ms"] += 60000
        self.stats["frames"] += 960000
        result = self.result("long", mic=True)
        self.assertEqual(result["result"], "INCOMPLETE")
        self.assertIn("sparse_dictation", result["issues"])

    def test_manual_refocus_is_not_a_switch_success(self):
        self.events.insert(1, dict(kind="focus", ms=1000, editor="B"))
        self.events.insert(2, dict(kind="focus", ms=2000, editor="A"))
        self.assertIn("switch_not_observed", self.result("switch")["issues"])

    def test_late_copy_does_not_exercise_delayed_restore(self):
        self.events.insert(6, dict(kind="replacement", ms=4201))
        self.assertIn("copy_outside_restore_delay", self.result("clipboard")["issues"])

    def test_duplicate_injection_start_is_reported(self):
        self.events.insert(3, dict(self.events[2]))
        self.assertIn("injection_accounting", self.result()["issues"])

    def test_archive_does_not_include_arbitrary_data(self):
        secret = "hidden-test-string"
        event = lab.clean_event(dict(message=secret, hint=secret, focus_window=secret,
                                     text=secret, id=1, session_id=secret, window_id=1,
                                     error_code=secret, type=secret, outcome=secret), 11)
        with tempfile.TemporaryDirectory() as folder:
            Path(folder, "private.log").write_text(secret)
            path = lab.write_report({"events": [event]}, Path(folder))
            with zipfile.ZipFile(path) as archive:
                self.assertEqual(archive.namelist(), ["events.json"])
                raw = archive.read("events.json")
                self.assertNotIn(secret.encode(), raw)
                self.assertEqual(json.loads(raw)[0]["window_id"], 1)
