# SPDX-License-Identifier: Apache-2.0
"""A long frame that arrives in small chunks costs one pass over it; a blank line split anywhere is still found."""

from __future__ import annotations

import time

from super_protocol.sse import SSEParser


def test_long_frame_in_small_chunks_is_read_in_one_pass() -> None:
    data = b"data: " + b"a" * 1_500_000 + b"\n\n"
    parser = SSEParser()
    started = time.perf_counter()
    frames = []
    for index in range(0, len(data), 7):
        frames += parser.feed(data[index : index + 7])
    assert [frame.data for frame in frames] == ["a" * 1_500_000]
    # Copying and searching everything pending on each chunk took 9 seconds for 320,000 characters in 64-byte chunks.
    assert time.perf_counter() - started < 1.5


def test_blank_line_split_anywhere_is_found() -> None:
    for text in (b"data: x\r\n\r\ndata: y\n\n", b"data: x\n\ndata: y\r\n\r\n"):
        for cut in range(1, len(text)):
            parser = SSEParser()
            frames = parser.feed(text[:cut]) + parser.feed(text[cut:])
            assert [frame.data for frame in frames] == ["x", "y"], (text, cut)
