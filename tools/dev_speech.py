#!/usr/bin/env python3
"""Local OpenAI-compatible STT/TTS for development on a Mac (no Docker).

    uv run --python 3.12 --with faster-whisper tools/dev_speech.py [--port 8000] [--whisper-model small]

- POST /v1/audio/speech         -> macOS `say` (default voice Meijia, zh-TW), 24 kHz s16le
- POST /v1/audio/transcriptions -> faster-whisper (CPU, int8), loaded on first use
- GET  /v1/models

Point both providers in config.yaml at http://127.0.0.1:8000/v1. This is a
dev stand-in for speaches; production uses speaches or a cloud provider.
"""

import argparse
import email.parser
import email.policy
import io
import json
import os
import subprocess
import tempfile
import threading
import time
import wave
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ARGS = None
_model = None
_model_lock = threading.Lock()


def whisper():
    global _model
    with _model_lock:
        if _model is None:
            from faster_whisper import WhisperModel  # imported lazily: TTS works without it

            t0 = time.time()
            _model = WhisperModel(ARGS.whisper_model, device="cpu", compute_type="int8")
            print(f"whisper model {ARGS.whisper_model} loaded in {time.time() - t0:.1f}s", flush=True)
        return _model


def synthesize(text: str, voice: str) -> bytes:
    """Return 24 kHz s16le mono PCM for text."""
    with tempfile.TemporaryDirectory() as d:
        out = os.path.join(d, "out.wav")
        subprocess.run(
            ["say", "-v", voice, "-o", out, "--file-format=WAVE", "--data-format=LEI16@24000", text],
            check=True,
            timeout=60,
        )
        with wave.open(out, "rb") as w:
            if w.getsampwidth() != 2 or w.getframerate() != 24000:
                raise RuntimeError("unexpected say output format")
            pcm = w.readframes(w.getnframes())
            if w.getnchannels() == 2:  # downmix (say is mono, but be safe)
                import array

                a = array.array("h", pcm)
                pcm = array.array("h", ((a[i] + a[i + 1]) // 2 for i in range(0, len(a), 2))).tobytes()
            return pcm


def pcm_to_wav(pcm: bytes, rate: int) -> bytes:
    buf = io.BytesIO()
    with wave.open(buf, "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(rate)
        w.writeframes(pcm)
    return buf.getvalue()


def parse_multipart(content_type: str, body: bytes) -> dict:
    msg = email.parser.BytesParser(policy=email.policy.HTTP).parsebytes(
        b"Content-Type: " + content_type.encode() + b"\r\n\r\n" + body
    )
    fields = {}
    for part in msg.iter_parts():
        name = part.get_param("name", header="content-disposition")
        fields[name] = part.get_payload(decode=True)
    return fields


class Handler(BaseHTTPRequestHandler):
    def _json(self, status, obj):
        data = json.dumps(obj, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path.rstrip("/") == "/v1/models":
            self._json(200, {"data": [{"id": "say"}, {"id": ARGS.whisper_model}]})
        else:
            self._json(404, {"error": "not found"})

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(length)
        try:
            if self.path == "/v1/audio/speech":
                req = json.loads(body)
                voice = req.get("voice") or ARGS.voice
                if voice not in ARGS.voices:
                    voice = ARGS.voice
                t0 = time.time()
                pcm = synthesize(req["input"], voice)
                fmt = req.get("response_format", "pcm")
                data = pcm if fmt == "pcm" else pcm_to_wav(pcm, 24000)
                print(f"tts {len(req['input'])} chars -> {len(pcm) / 48000:.1f}s audio in {time.time() - t0:.2f}s", flush=True)
                self.send_response(200)
                self.send_header("Content-Type", "audio/pcm" if fmt == "pcm" else "audio/wav")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)
            elif self.path == "/v1/audio/transcriptions":
                f = parse_multipart(self.headers["Content-Type"], body)
                lang = (f.get("language") or b"").decode() or None
                prompt = (f.get("prompt") or b"").decode() or None
                with tempfile.NamedTemporaryFile(suffix=".wav") as tmp:
                    tmp.write(f["file"])
                    tmp.flush()
                    t0 = time.time()
                    segments, info = whisper().transcribe(tmp.name, language=lang, initial_prompt=prompt, vad_filter=False)
                    text = "".join(s.text for s in segments).strip()
                print(f"stt {info.duration:.1f}s audio -> {len(text)} chars in {time.time() - t0:.2f}s", flush=True)
                self._json(200, {"text": text, "language": info.language})
            else:
                self._json(404, {"error": "not found"})
        except Exception as e:  # dev tool: report every failure as JSON
            print(f"error on {self.path}: {e!r}", flush=True)
            self._json(500, {"error": str(e)})

    def log_message(self, format, *args):  # noqa: A002 (silence per-request logs)
        pass


def main():
    global ARGS
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--host", default="127.0.0.1")
    p.add_argument("--port", type=int, default=8000)
    p.add_argument("--voice", default="Meijia", help="macOS voice (say -v '?')")
    p.add_argument("--whisper-model", default="small", help="faster-whisper model: small, medium, large-v3, turbo …")
    p.add_argument("--preload", action="store_true", help="load the Whisper model at start")
    ARGS = p.parse_args()
    out = subprocess.run(["say", "-v", "?"], capture_output=True, text=True).stdout
    ARGS.voices = {line.split("  ")[0].split(" (")[0].strip() for line in out.splitlines() if line.strip()}
    if ARGS.preload:
        whisper()
    print(f"dev speech on http://{ARGS.host}:{ARGS.port}/v1 (voice {ARGS.voice}, whisper {ARGS.whisper_model})", flush=True)
    ThreadingHTTPServer((ARGS.host, ARGS.port), Handler).serve_forever()


if __name__ == "__main__":
    main()
