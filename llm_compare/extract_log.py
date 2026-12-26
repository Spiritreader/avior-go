#!/usr/bin/env python3
"""Extract a recording's .txt/.log metadata through movie_nfo_lib.

Thin runtime adapter like compare.py: no parsing logic lives here, so every
consumer (avior-go, add_rating_ui) reads logs with the same implementation.

Input (stdin):  {"base_path": "/media/tv/DokHD/Chamaeleon"}
Output (stdout): {"title": "...", "info": "...", "description": "..."}
"""
from __future__ import annotations

import contextlib
import json
import sys

from movie_metadata.metadata import extract_txt_metadata


def main() -> int:
    try:
        request = json.load(sys.stdin)
        base_path = request.get("base_path", "")
        if not isinstance(base_path, str) or not base_path:
            raise ValueError("base_path must be a non-empty string")
        with contextlib.redirect_stdout(sys.stderr):
            metadata = extract_txt_metadata(base_path) or {}
        response = {
            "title": str(metadata.get("title") or ""),
            "info": str(metadata.get("info_line") or ""),
            "description": str(metadata.get("description") or ""),
        }
        json.dump(response, sys.stdout, ensure_ascii=False)
        sys.stdout.write("\n")
        return 0
    except Exception as exc:
        print(f"log metadata extraction failed: {type(exc).__name__}: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
