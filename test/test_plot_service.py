"""Exercise the installed movie_nfo_lib and adapter without using provider quota."""

import json
import os
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import subprocess
import sys
import threading
import unittest


ADAPTER = Path(__file__).resolve().parents[1] / "llm_compare" / "compare.py"
PLOTS = {
    "left": "A detective finds a missing witness while investigating a robbery at the station.",
    "right": "During a robbery investigation a police officer tracks down the missing witness.",
    "threshold": 0.79,
}


class PlotServiceTest(unittest.TestCase):
    def compare(self, score):
        class Gateway(BaseHTTPRequestHandler):
            def reply(self, body, status=200):
                self.send_response(status)
                self.end_headers()
                self.wfile.write(json.dumps(body).encode())

            def do_GET(self):
                if self.path != "/v1/tasks":
                    return self.send_error(404)
                steps = [dict(id=key, model=key, api="decisions", typed=True, parallelism=1,
                              timeout_seconds=30, allow_queries=False) for key in ("first", "second")]
                self.reply(dict(revision=1, independent_quotas=False, tasks=[
                    dict(id="decision", name="Decision", kind="decision", steps=steps),
                ]))

            def do_POST(self):
                if self.path != "/v1/decisions":
                    return self.send_error(404)
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                # The first route passes preflight but fails on the actual comparison.
                if body["input_text"] == "preflight":
                    value = 1.0
                elif body["id"] == "first" or score is None:
                    return self.reply({}, 503)
                else:
                    value = score
                self.reply(dict(model=body["id"], usage={"total_tokens": 42},
                                answers={"same_movie": {"type": "noul", "noul": value}}))

        with HTTPServer(("127.0.0.1", 0), Gateway) as server:
            url = f"http://127.0.0.1:{server.server_port}"
            thread = threading.Thread(target=server.serve_forever, args=(0.05,))
            thread.start()
            try:
                return subprocess.run(
                    [sys.executable, str(ADAPTER)], input=json.dumps(PLOTS), text=True,
                    capture_output=True, timeout=15,
                    env=dict(os.environ, LLM_SERVICE_URL=url, NO_PROXY="127.0.0.1", PYTHONUTF8="1"),
                ), url
            finally:
                server.shutdown()
                thread.join()

    def test_actual_fallback_can_return_a_valid_zero(self):
        result, url = self.compare(0.0)
        self.assertEqual(result.returncode, 0, result.stderr)
        response = json.loads(result.stdout)
        self.assertEqual(response["score"], 0.0)
        self.assertFalse(response["same_content"])
        self.assertEqual(response["used_model"], "second")
        self.assertEqual(response["used_url"], url)
        self.assertEqual(response["tokens_used"], 42)
        self.assertEqual(response["max_tokens"], 0)  # Typed Decisions have no generation budget.

    def test_exhausted_routes_are_not_a_zero_score(self):
        result, _ = self.compare(None)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("LLM error:", result.stderr)
        self.assertEqual(result.stdout, "")
