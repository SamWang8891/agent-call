#!/usr/bin/env python3
"""OpenAI-compatible TTS (POST /v1/audio/speech) backed by Microsoft Edge's
online voices through the `edge-tts` library — Taiwanese voices such as
zh-TW-HsiaoChenNeural, free, needs internet.

Edge's endpoint changes now and then; when synthesis starts failing with 403,
rebuild the image to get the newest edge-tts: docker compose build --pull edge-tts

Env: API_KEY (optional bearer key), DEFAULT_VOICE, PORT (5050).
response_format: pcm (24 kHz s16le mono, default), wav, mp3.
"""

import asyncio
import json
import os
import subprocess
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import edge_tts

API_KEY = os.environ.get("API_KEY", "")
DEFAULT_VOICE = os.environ.get("DEFAULT_VOICE", "zh-TW-HsiaoChenNeural")
PORT = int(os.environ.get("PORT", "5050"))


async def synth_mp3(text: str, voice: str, rate: str) -> bytes:
    audio = bytearray()
    async for chunk in edge_tts.Communicate(text, voice, rate=rate).stream():
        if chunk["type"] == "audio":
            audio += chunk["data"]
    if not audio:
        raise RuntimeError("edge-tts returned no audio")
    return bytes(audio)


def transcode(mp3: bytes, fmt: str) -> bytes:
    out = "s16le" if fmt == "pcm" else "wav"
    return subprocess.run(
        ["ffmpeg", "-loglevel", "error", "-i", "pipe:0", "-f", out, "-ac", "1", "-ar", "24000", "pipe:1"],
        input=mp3, capture_output=True, check=True, timeout=60,
    ).stdout


class Handler(BaseHTTPRequestHandler):
    def _send(self, status, body: bytes, ctype: str):
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _error(self, status, msg):
        self._send(status, json.dumps({"error": msg}).encode(), "application/json")

    def do_GET(self):
        if self.path in ("/health", "/healthz"):
            self._send(200, b'{"ok":true}', "application/json")
        elif self.path.rstrip("/") == "/v1/models":
            self._send(200, b'{"data":[{"id":"tts-1"}]}', "application/json")
        else:
            self._error(404, "not found")

    def do_POST(self):
        if self.path != "/v1/audio/speech":
            return self._error(404, "not found")
        if API_KEY and self.headers.get("Authorization", "") != f"Bearer {API_KEY}":
            return self._error(401, "bad api key")
        try:
            req = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))))
            text = (req.get("input") or "").strip()
            if not text:
                return self._error(400, "input is empty")
            voice = req.get("voice") or DEFAULT_VOICE
            if "-" not in voice:  # OpenAI voice names (alloy, …) → default
                voice = DEFAULT_VOICE
            speed = float(req.get("speed") or 1.0)
            rate = f"{round((speed - 1) * 100):+d}%"
            fmt = req.get("response_format") or "pcm"
            mp3 = asyncio.run(synth_mp3(text, voice, rate))
            if fmt == "mp3":
                return self._send(200, mp3, "audio/mpeg")
            if fmt not in ("pcm", "wav"):
                return self._error(400, "response_format must be pcm, wav or mp3")
            data = transcode(mp3, fmt)
            self._send(200, data, "audio/pcm" if fmt == "pcm" else "audio/wav")
        except Exception as e:  # report every failure as JSON (the caller logs it)
            self._error(502, f"{type(e).__name__}: {e}")

    def log_message(self, format, *args):  # noqa: A002
        pass


if __name__ == "__main__":
    print(f"edge-tts on :{PORT} (default voice {DEFAULT_VOICE})", flush=True)
    ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
