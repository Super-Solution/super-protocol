# SPDX-License-Identifier: Apache-2.0
"""Incremental Server-Sent Events parser, ported from `parseSSE` in implementations/typescript/src/router.ts.

Feed raw bytes as they arrive; frames come back as soon as their blank line does. It copes with any
chunk boundary (including inside a multi-byte character) and with LF or CRLF line ends. Pending
text is limited to `max_frame_bytes` UTF-16 code units, like the reference. Never logs content.
"""

from __future__ import annotations

import codecs
import re
from typing import NamedTuple

from . import _js as js

DEFAULT_MAX_FRAME_BYTES = 2_000_000


class StreamFrameTooLarge(Exception):
    """The pending text grew past the limit before a frame ended (code `stream_frame_too_large`)."""

    code = "stream_frame_too_large"


class Frame(NamedTuple):
    event: str
    data: str


def _utf16_length(text: str) -> int:
    return len(text.encode("utf-16-le")) // 2


_BLANK_LINE = re.compile(r"\r?\n\r?\n")
_LINE_END = re.compile(r"\r?\n")


def _parse_frame(frame: str) -> Frame | None:
    event = "message"
    data: list[str] = []
    for line in _LINE_END.split(frame):
        if line.startswith("event:"):
            event = js.trim(line[6:])
        if line.startswith("data:"):
            value = line[5:]
            data.append(value[1:] if value.startswith(" ") else value)
    return Frame(event, "\n".join(data)) if data else None


class SSEParser:
    """Text with no blank line yet is kept in pieces and only the newest piece is searched, plus the three
    characters before it (a blank line may be split across chunks): a long frame that arrives in small chunks costs
    one pass over it, not one copy and one search of everything so far per chunk."""

    def __init__(self, max_frame_bytes: int = DEFAULT_MAX_FRAME_BYTES) -> None:
        self._max = max_frame_bytes
        self._decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
        self._pieces: list[str] = []
        self._units = 0  # UTF-16 length of everything in _pieces
        self._tail = ""  # the last three characters of the pending text
        self._started = False  # the first decoded text has arrived: only that one may start with a byte order mark

    def _decode(self, chunk: bytes, final: bool) -> str:
        text = self._decoder.decode(chunk, final=final)
        if text and not self._started:
            # TextDecoder drops a byte order mark at the start of the stream (and only there).
            self._started = True
            text = text.removeprefix("\ufeff")
        return text

    def feed(self, chunk: bytes) -> list[Frame]:
        """Add bytes; return the frames they completed. Raises StreamFrameTooLarge."""
        return self._take(self._decode(chunk, False))

    def finish(self) -> list[Frame]:
        """Flush the decoder at end of stream. A frame without its blank line is dropped."""
        return self._take(self._decode(b"", True))

    def _take(self, text: str) -> list[Frame]:
        if text:
            self._units += _utf16_length(text)
        if self._units > self._max:
            raise StreamFrameTooLarge()
        window = self._tail + text
        if _BLANK_LINE.search(window) is None:
            if text:
                self._pieces.append(text)
                if len(self._pieces) > 4096:
                    self._pieces = ["".join(self._pieces)]
                self._tail = window[-3:]
            return []
        frames: list[Frame] = []
        buffer = "".join(self._pieces) + text
        while (found := _BLANK_LINE.search(buffer)) is not None:
            frame = _parse_frame(buffer[: found.start()])
            buffer = buffer[found.end() :]
            if frame is not None:
                frames.append(frame)
        self._pieces = [buffer] if buffer else []
        self._units = _utf16_length(buffer)
        self._tail = buffer[-3:]
        return frames
