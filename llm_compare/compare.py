#!/usr/bin/env python3
"""Compare two descriptions through movie_nfo_lib's configured LLM pipeline."""
from __future__ import annotations

import contextlib
import json
import math
import os
import re
import sys

from movie_metadata import llm, llm_client
from movie_metadata.config import RunConfig


def _metadata_value(text: str, label: str, default: str) -> str:
    match = re.search(rf"^{re.escape(label)}:\s*(.*?)\s*$", text, re.MULTILINE)
    return match.group(1) if match else default

def _metadata_number(text: str, label: str, default: int | float) -> int | float:
    value = _metadata_value(text, label, "")
    if not value:
        return default
    try:
        normalized = value[:-1].strip() if value.endswith("s") else value
        return float(normalized) if isinstance(default, float) else int(normalized)
    except ValueError:
        return default


def main() -> int:
    try:
        request = json.load(sys.stdin)
        left = request.get("left", "")
        right = request.get("right", "")
        threshold = float(request["threshold"])
        if not isinstance(left, str) or not isinstance(right, str):
            raise ValueError("left and right must be strings")
        if not math.isfinite(threshold) or not 0 <= threshold <= 1:
            raise ValueError("threshold must be finite and within [0, 1]")
        if not llm_client.enabled():
            raise RuntimeError("LLM_SERVICE_URL is required for plot comparisons")
        cfg = RunConfig(max_tokens_deep=int(os.environ.get("AVIOR_LLM_MAX_TOKENS", "100")))
        with contextlib.redirect_stdout(sys.stderr):
            score, explanation = llm.smart_compare_cached(left, right, cfg)

        # A failed comparison also returns 0.0. Only an actual result may
        # distinguish two films; the preflight selection is not that result.
        used_instance = llm.comparison_client_key()
        if explanation.startswith("LLM error:") or not used_instance:
            raise RuntimeError(explanation or "No plot comparison result")
        used_model = llm.model_for_client(used_instance)
        score = float(score)
        if not math.isfinite(score) or not 0 <= score <= 1:
            raise ValueError("LLM score must be finite and within [0, 1]")
        json.dump(
            {
                "score": score,
                "same_content": score > threshold,
                "explanation": explanation,
                "used_instance": used_instance,
                "used_model": used_model,
                "used_url": os.environ["LLM_SERVICE_URL"].strip().rstrip("/"),
                "max_tokens": _metadata_number(explanation, "Deep model tokens_passed", cfg.max_tokens_deep),
                "tokens_used": _metadata_number(explanation, "Deep model tokens_used", 0),
                "elapsed_seconds": _metadata_number(explanation, "Time deepcompare", 0.0),
                "finish_reason": _metadata_value(explanation, "Deep model finish reason", ""),
            },
            sys.stdout,
            ensure_ascii=False,
        )
        sys.stdout.write("\n")
        return 0
    except Exception as exc:
        print(f"description comparison failed: {type(exc).__name__}: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
