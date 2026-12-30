#!/usr/bin/env bash
# Integration test for a fresh GitHub runner, never for a user's desktop.
set -euo pipefail
if [[ ${GITHUB_ACTIONS:-} != true || ! ${DISPLAY:-} =~ ^:[0-9]+$ ]] ||
   ! pgrep -f "^([^ ]*/)?Xvfb $DISPLAY " >/dev/null; then
    echo "Run this CI test under xvfb-run on GitHub Actions." >&2
    exit 2
fi

tmp=$(mktemp -d)
cleanup() {
    local status=$?
    trap - EXIT
    if [[ -n ${lab:-} ]]; then kill -TERM "$lab" 2>/dev/null || true; fi
    kill "${wm:-}" "${pulse:-}" 2>/dev/null || true
    if (( status != 0 )) && [[ -f "$tmp/lab.log" ]]; then
        tail -n 30 "$tmp/lab.log" >&2
    fi
    rm -rf -- "$tmp"
}
trap cleanup EXIT

# Start with no hardware detection. Both the monitor and the player use a
# private PulseAudio socket, so a host PipeWire service cannot steal the test.
export XDG_SESSION_TYPE=x11 XDG_RUNTIME_DIR="$tmp" PULSE_SERVER="unix:$tmp/audio"
export PULSE_SOURCE=s2t_ci.monitor PULSE_COOKIE="$tmp/cookie"
unset WAYLAND_DISPLAY
pulseaudio -n --daemonize=no --exit-idle-time=-1 \
    -L "module-native-protocol-unix socket=$tmp/audio" \
    -L "module-null-sink sink_name=s2t_ci channels=1 rate=16000" >"$tmp/pulse.log" 2>&1 &
pulse=$!
openbox >"$tmp/wm.log" 2>&1 &
wm=$!
for _ in {1..80}; do
    if pactl info >/dev/null 2>&1 && xdotool get_desktop >/dev/null 2>&1; then break; fi
    sleep 0.1
done
pactl list sources short | grep -F s2t_ci.monitor
xdotool get_desktop >/dev/null

# Take a single utterance after the two long pauses in the pinned RU fixture.
# Keep it short enough that Stop comes before Silero's trailing-silence gate.
/usr/bin/python3 - "$tmp/phrase.wav" "$tmp/long.wav" <<'PY'
import sys
import wave

with wave.open("testdata/tinyasr/ru.wav", "rb") as src, wave.open(sys.argv[1], "wb") as dst:
    dst.setparams(src.getparams())
    frames = round(2.2 * src.getframerate())
    src.setpos(src.getnframes() - frames)
    phrase = src.readframes(frames)
    dst.writeframes(phrase)
    gap = bytes(src.getframerate() * src.getnchannels() * src.getsampwidth())
    with wave.open(sys.argv[2], "wb") as long_clip:
        long_clip.setparams(src.getparams())
        long_clip.writeframes((phrase + gap) * 20)
PY

cd dist
env --default-signal=INT /usr/bin/python3 ubuntu_check.py --minutes 1 >"$tmp/lab.log" 2>&1 &
lab=$!
expect() {
    for _ in {1..180}; do
        if grep -Fq "$1" "$tmp/lab.log"; then return; fi
        kill -0 "$lab" 2>/dev/null || break
        sleep 0.1
    done
    echo "Not observed: $1" >&2
    return 1
}

a=$(timeout 10s xdotool search --sync --onlyvisible --name '^Speak2Type Lab A$')
xdotool windowactivate --sync "$a"
sleep 0.25
xdotool key Return
for stage in short switch clipboard long; do
    expect "READY $stage"
    target=$a
    wav=$tmp/phrase.wav
    if [[ $stage == long ]]; then
        target=$b
        wav=$tmp/long.wav
    fi
    xdotool windowactivate --sync "$target"
    sleep 0.5
    xdotool key F8
    expect "RECORDING $stage"
    if [[ $stage == switch ]]; then
        b=$(xdotool search --onlyvisible --name '^Speak2Type Lab B$')
        xdotool windowactivate --sync "$b"
        xdotool mousemove --window "$b" 90 430 click 1
        [[ $(xdotool getactivewindow) == "$b" ]]
    fi
    sleep 0.25
    paplay --device=s2t_ci --latency-msec=80 "$wav"
    sleep 0.15
    xdotool key F8
    expect "RESULT $stage PASS"
    echo "F8 + Pulse monitor + TinyASR + Tk: $stage PASS"
done
wait "$lab"
lab=
shopt -s nullglob
reports=(speak2type-report-*.zip)
[[ ${#reports[@]} == 1 ]]
mv -- "${reports[0]}" "$tmp/report.zip"
/usr/bin/python3 - "$tmp/report.zip" <<'PY'
import sys
import zipfile

with zipfile.ZipFile(sys.argv[1]) as report:
    if not report.namelist() or report.testzip() is not None:
        sys.exit("Empty or corrupt report")
PY

/usr/bin/python3 - "$tmp/report.zip" <<'CHECK'
import json
import sys
import zipfile

with zipfile.ZipFile(sys.argv[1]) as archive:
    assert sorted(archive.namelist()) == ["events.json", "results.json", "samples.json", "summary.json"]
    assert json.loads(archive.read("summary.json"))["result"] == "PASS"
    result = json.loads(archive.read("results.json"))[-1]
    print("Sustained test", result)
    assert result["stage"] == "long" and result["fragments"] >= 18
    assert result["lost_samples"] == 0 and result["editor_bytes"]["A"] == 0
CHECK
