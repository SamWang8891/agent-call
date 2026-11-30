#!/usr/bin/env bash
# Synthesizes every bundled agentcall sound with ffmpeg (aevalsrc only, no
# external assets) and writes CAF files (16-bit PCM, 24 kHz, mono) into
# ios/AgentCall/Resources/Sounds/.
#
#   tools/gen_earcons.sh            # uses ffmpeg from PATH (or $FFMPEG)
#   FFMPEG=/opt/local/bin/ffmpeg tools/gen_earcons.sh
#
# Output is bit-exact for a given ffmpeg version, so re-running it only
# shows up in git when a sound actually changed.
#
# Sounds (plan.md section 5.5):
#   ringtone.caf         CallKit ringtone: loud, sharp 4-beep alarm pattern, 22 s
#                        (CallKit loops it; it must stay <= 30 s and be a .caf
#                        in the main bundle)
#   listen_beep.caf      880 Hz, 150 ms, raised fades: "your turn to speak"
#   processing_loop.caf  C5 E5 G5 C6, 90 ms each, 60 ms gaps, then
#                        PROCESSING_GAP_S of silence before it repeats;
#                        sample-exact length, starts/ends at zero → seamless loop
#   done.caf             two short rising tones
#   error.caf            two short falling tones
#   silence.caf          0.5 s of silence: CallKit ringtone of the unit-test
#                        host, so simulator test runs make no sound
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="${OUT_DIR:-$ROOT/ios/AgentCall/Resources/Sounds}"
RATE=24000

# Silence after the fourth note of processing_loop.caf before the pattern
# repeats (seconds). The four notes take 0.54 s.
PROCESSING_GAP_S=1.2

find_ffmpeg() {
  if [[ -n "${FFMPEG:-}" ]]; then
    echo "$FFMPEG"
    return
  fi
  local candidate
  for candidate in "$(command -v ffmpeg || true)" /opt/local/bin/ffmpeg /opt/homebrew/bin/ffmpeg /usr/local/bin/ffmpeg; do
    if [[ -n "$candidate" && -x "$candidate" ]]; then
      echo "$candidate"
      return
    fi
  done
  echo "error: ffmpeg not found; install it or set FFMPEG=/path/to/ffmpeg" >&2
  exit 1
}

FFMPEG_BIN="$(find_ffmpeg)"
mkdir -p "$OUT_DIR"

# tone FREQ START DUR AMP ATTACK RELEASE [DECAY]
# Prints an aevalsrc sub-expression: a sine (plus a soft 3rd harmonic) that is
# non-zero only inside [START, START+DUR], with linear attack/release ramps and
# an optional exponential decay (per second) for a softer "ding".
tone() {
  local f="$1" s="$2" d="$3" a="$4" atk="$5" rel="$6" decay="${7:-0}"
  local e="$s+$d"
  printf '%s' "between(t,$s,$e)*$a*min(1,min((t-$s)/$atk,($e-t)/$rel))*exp(-(t-$s)*$decay)*(0.85*sin(2*PI*$f*(t-$s))+0.15*sin(6*PI*$f*(t-$s)))"
}

# synth NAME SECONDS EXPRESSION
# Renders EXPRESSION for exactly SECONDS (sample-exact length) into NAME.caf.
synth() {
  local name="$1" seconds="$2" expr="$3"
  local samples
  samples="$(awk -v s="$seconds" -v r="$RATE" 'BEGIN { printf "%d", s * r + 0.5 }')"
  local out="$OUT_DIR/$name.caf"
  "$FFMPEG_BIN" -hide_banner -loglevel error -y \
    -f lavfi -i "aevalsrc=exprs='$expr':s=$RATE:d=$seconds" \
    -af "apad=whole_len=$samples,atrim=end_sample=$samples" \
    -ac 1 -ar "$RATE" -c:a pcm_s16le -bitexact -map_metadata -1 -f caf "$out"
  echo "wrote $out ($seconds s, $samples samples)"
}

# --- ringtone.caf ----------------------------------------------------------
# Period 1 s: four 80 ms beeps every 125 ms, then ~545 ms of silence.
# 2400 Hz plus its 3rd harmonic (7200 Hz) for a piezo-like, sharp sound;
# 4 ms ramps avoid clicks without softening the attack.
U='mod(t,1)'
W="mod($U,0.125)"
RING_EXPR="1.3*lt(floor($U/0.125),4)*lt($W,0.08)*min(1,min($W/0.004,(0.08-$W)/0.004))*(0.75*sin(2*PI*2400*t)+0.25*sin(2*PI*7200*t))"
synth ringtone 22 "$RING_EXPR"

# --- listen_beep.caf -------------------------------------------------------
# Pure 880 Hz, 150 ms, 20 ms raised fades in and out.
synth listen_beep 0.15 "0.6*sin(2*PI*880*t)*min(1,min(t/0.02,(0.15-t)/0.02))"

# --- processing_loop.caf ---------------------------------------------------
# C5 E5 G5 C6, 90 ms each, starts 150 ms apart (60 ms gaps), last note ends at
# 540 ms; then PROCESSING_GAP_S of silence. Starts and ends at zero so the
# loop point is seamless.
PROC_EXPR="$(tone 523.25 0.00 0.09 0.45 0.005 0.02 6)+$(tone 659.25 0.15 0.09 0.45 0.005 0.02 6)+$(tone 783.99 0.30 0.09 0.45 0.005 0.02 6)+$(tone 1046.50 0.45 0.09 0.45 0.005 0.02 6)"
PROC_LEN="$(awk -v g="$PROCESSING_GAP_S" 'BEGIN { printf "%.3f", 0.54 + g }')"
synth processing_loop "$PROC_LEN" "$PROC_EXPR"

# --- done.caf --------------------------------------------------------------
# G5 then D6 (rising).
DONE_EXPR="$(tone 783.99 0.00 0.10 0.55 0.005 0.03)+$(tone 1174.66 0.13 0.15 0.55 0.005 0.05)"
synth done 0.32 "$DONE_EXPR"

# --- error.caf -------------------------------------------------------------
# B4 then E4 (falling).
ERROR_EXPR="$(tone 493.88 0.00 0.15 0.6 0.005 0.03)+$(tone 329.63 0.19 0.23 0.6 0.005 0.06)"
synth error 0.46 "$ERROR_EXPR"

# --- silence.caf -----------------------------------------------------------
synth silence 0.5 "0"
