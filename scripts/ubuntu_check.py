#!/usr/bin/env python3
"""Run the local Speak2Type Ubuntu field check. No network or raw logs."""
import argparse
import collections
import datetime
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import re
import secrets
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time
import zipfile

TITLES = {key: "Speak2Type Lab " + key for key in "AB"}
KINDS = set("""recording_started recording_stopped transcription_started transcription_finished
injection_started injection_finished window_finished done session_failed error subscriber_dropped
hotkey_registered""".split())
CODES = set("""input_complete silence asr_order asr_error asr_results_closed asr_submit_failed
asr_overflow capture_read capture_stop vad_error audio_overflow fallback_truncated
inject_failed inject_unavailable input_overflow input_suspended window_accounting
focus_guard cancelled session_cancelled toggle_failed session_start_failed hotkey_disabled""".split())
COUNTERS = ("window_count", "finished_windows", "failed_windows", "pending_asr", "pending_input")
CAPTURE = ("frames", "callbacks", "lost_samples", "unread_samples")
PROMPTS = {
    "short": "Проверка микрофона. Сегодня утром я вышел из дома и пошёл за кофе.",
    "switch": "Голос записан в первом окне. Во втором окне должно остаться пусто.",
    "clipboard": "Новая копия должна остаться в буфере обмена.",
    "long": "Рассказывай о проекте. Чередуй короткие фразы, паузы и речь без пауз. "
            "Время от времени называй номер минуты. Не диктуй личные данные.",
}
NAMES = {"short": "Микрофон", "switch": "Смена окна", "clipboard": "Буфер обмена",
         "long": "Длительная диктовка"}
MARKER = "Speak2Type test"
REPLACEMENT = "Speak2Type new copy"


class StopCheck(Exception):
    """Only fixed diagnostic codes may be used as arguments."""


def emit(*args):
    print(*args, flush=True)


def numeric(msg, keys):
    return {k: msg[k] for k in keys if type(msg.get(k)) is int and msg[k] >= 0}


def clean_event(raw, now):
    # Never store raw IPC, window titles, errors, prompts or daemon stdout.
    kind = raw.get("type")
    result = dict(ms=now, kind=kind if kind in KINDS else "unknown")
    result.update(numeric(raw, ("id", "session_id", "window_id", "text_len")))
    for key in ("outcome", "error_code"):
        if key in raw:
            result[key] = raw[key] if raw[key] in CODES else "unknown"
    return result


def process_sample(pid):
    # Linux /proc fields 14,15 and 24. CPU time excludes child processes.
    fields = Path("/proc", str(pid), "stat").read_text().rsplit(")", 1)[1].split()
    cpu = (int(fields[11]) + int(fields[12])) / os.sysconf("SC_CLK_TCK")
    rss = int(fields[21]) * os.sysconf("SC_PAGE_SIZE")
    return {"cpu_ms": round(cpu * 1000), "rss_kib": rss // 1024}


def evaluate(stage, events, status, stats, sizes, target, clipboard_ok, duration, mic):
    """Compare independent observations from the service, capture and editors."""
    problems = []
    incomplete = []
    by = collections.defaultdict(list)
    for event in events:
        by[event["kind"]].append(event)
    w = by["window_finished"]
    count = status["window_count"]
    inserted = [e["window_id"] for e in w if e.get("outcome") == "input_complete"]
    end = by["transcription_finished"]
    length = end[0].get("text_len", 0) if end else 0
    if (len(by["done"]) != 1 or by["session_failed"] or by["error"] or status["failed_windows"]
            or status["state"] != "idle" or status["pending_asr"] or status["pending_input"]):
        problems.append("session_failed")
    if (len(end) != 1 or len(by["recording_started"]) != 1 or len(by["recording_stopped"]) != 1
            or by["subscriber_dropped"] or by["gap"] or status["finished_windows"] != count
            or sorted(e.get("window_id", 0) for e in w) != list(range(1, count + 1))):
        problems.append("event_accounting")
    if not length or not inserted:
        problems.append("no_speech_output")
    if not stats["frames"] or not stats["callbacks"]:
        problems.append("no_mic_frames")
    if stats["lost_samples"]:
        problems.append("audio_overflow")
    if stats["unread_samples"]:
        problems.append("unread_audio")
    begin = by["recording_started"][0]["ms"]
    stop = by["recording_stopped"][0]["ms"] if by["recording_stopped"] else events[-1]["ms"]
    pasted = by["paste"]
    if not mic:
        other = "B" if target == "A" else "A"
        if sizes[other] or any(p["editor"] != target for p in pasted):
            problems.append("wrong_window")
        # The Go worker adds one space after each non-empty fragment.
        if sizes[target] != length + len(inserted) or len(pasted) != len(inserted):
            problems.append("paste_mismatch")
        if stage == "switch":
            prior = events[:events.index(by["injection_started"][0])] if by["injection_started"] else []
            focuses = [e["editor"] for e in prior if e["kind"] == "focus" and begin <= e["ms"] <= stop]
            if not focuses or focuses[-1] != "B":
                incomplete.append("switch_not_observed")
        if not clipboard_ok or (stage == "clipboard" and not by["replacement"]):
            problems.append("clipboard")
        elif stage == "clipboard":
            kinds = [e["kind"] for e in events]
            if not pasted or not by["injection_finished"] or not (
                    kinds.index("paste") < kinds.index("replacement") < kinds.index("injection_finished")):
                incomplete.append("copy_outside_restore_delay")
    if stage == "long":
        if stop - begin < duration * 1000:
            incomplete.append("early_stop")
        if stats["frames"] < 0.95 * (stop - begin) * 16:
            incomplete.append("low_capture_coverage")
        hits = [e["ms"] for e in by["injection_started"] if e["ms"] < stop]
        points = [begin] + hits + [stop]
        if len(inserted) < duration // 30 or any(b - a > 60000 for a, b in zip(points, points[1:])):
            incomplete.append("sparse_dictation")
    pairs = {e["window_id"]: e["ms"] for e in by["injection_started"]}
    times = [e["ms"] - pairs[e["window_id"]] for e in by["injection_finished"]
             if e.get("window_id") in pairs]
    if (inserted != sorted(inserted) or [e["window_id"] for e in by["injection_finished"]] != inserted
            or [e["window_id"] for e in by["injection_started"]] != inserted
            or len(times) != len(inserted) or len(pairs) != len(inserted) or any(t < 0 for t in times)):
        problems.append("injection_accounting")
    verdict = "FAIL" if problems else "INCOMPLETE" if incomplete else "PASS"
    return dict(stage=stage, result=verdict, issues=problems + incomplete, recording_ms=stop - begin,
                stop_to_terminal_ms=next((e["ms"] - stop for e in events if e["kind"] in ("done", "session_failed")), None),
                stop_to_asr_finished_ms=end[0]["ms"] - stop if end else None,
                last_paste_relative_to_stop_ms=pasted[-1]["ms"] - stop if pasted else None,
                paste_worker_p95_ms=sorted(times)[math.ceil(.95 * len(times)) - 1] if times and not mic else None,
                text_bytes=length, fragments=len(inserted), target=target, editor_bytes=sizes,
                clipboard_ok=clipboard_ok, **numeric(status, COUNTERS), **numeric(stats, CAPTURE))


def write_report(report, folder):
    stamp = datetime.datetime.now().strftime("%Y%m%d-%H%M%S")
    path = folder / ("speak2type-report-" + stamp + "-" + secrets.token_hex(3) + ".zip")
    # No directory scans. Build every entry from the selected in-memory fields.
    with zipfile.ZipFile(path, "x", compression=zipfile.ZIP_DEFLATED) as archive:
        for name, data in report.items():
            archive.writestr(name + ".json", json.dumps(data, indent=2, ensure_ascii=False) + "\n")
    return path


def runtime_paths():
    runtime = Path(os.environ.get("XDG_RUNTIME_DIR") or Path.home() / ".cache") / "speak2type"
    return runtime / "speak2type.sock", runtime / "speak2type.pid"


def start_service(base, binary, private, mic, language):
    endpoint, pidfile = runtime_paths()
    for file in (pidfile, pidfile.with_name("speak2type_tray.pid")):
        if file.exists():
            value = file.read_text().strip()
            if value.isdecimal() and Path("/proc", value).is_dir():
                raise StopCheck("already_running")
    if endpoint.exists():
        with socket.socket(socket.AF_UNIX) as old:
            old.settimeout(.2)
            try:
                old.connect(str(endpoint))
            except (ConnectionRefusedError, FileNotFoundError):
                pass
            else:
                raise StopCheck("already_running")
    # Retain XDG_RUNTIME_DIR for the real audio server and Speak2Type lock.
    env = dict(os.environ, SPEAK2TYPE_DAEMON="1", XDG_CONFIG_HOME=private, XDG_STATE_HOME=private)
    args = [str(binary), "run", "--asr-provider", "tinyasr", "--lang", language]
    args += ["--dry-run", "--no-hotkey"] if mic else ["--hotkey", "f8"]
    return subprocess.Popen(args, cwd=base, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                            stderr=subprocess.DEVNULL, start_new_session=True)


def connect_owned(pid):
    endpoint, pidfile = runtime_paths()
    try:
        if pidfile.read_text().strip() != str(pid):
            return None
        conn = socket.socket(socket.AF_UNIX)
        conn.settimeout(.25)
        try:
            conn.connect(str(endpoint))
            peer = conn.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i"))
            if struct.unpack("3i", peer)[:2] != (pid, os.getuid()):
                raise StopCheck("wrong_process")
            conn.setblocking(False)
            return conn
        except BaseException:
            conn.close()
            raise
    except (FileNotFoundError, ConnectionRefusedError):
        return None


def identify_editor(window):
    # Tk's X11 wrapper can lack _NET_WM_PID. RobotGo uses that property
    # both to read a title and to request focus. Touch only our own wrapper.
    win = window.winfo_toplevel()
    win.update_idletasks()
    env = dict(os.environ, LC_ALL="C")
    try:
        tree = subprocess.check_output(["xwininfo", "-id", hex(win.winfo_id()), "-tree"],
                                       env=env, stderr=subprocess.DEVNULL, timeout=3).decode("ascii", "replace")
        parent = re.search(r'Parent window id: (0x[0-9a-fA-F]+) "([^"]+)"', tree)
        if not parent or parent[2] != win.title():
            raise StopCheck("editor_identity")
        subprocess.run(["xprop", "-id", parent[1], "-f", "_NET_WM_PID", "32c",
                        "-set", "_NET_WM_PID", str(os.getpid())],
                       env=env, stderr=subprocess.DEVNULL, timeout=3, check=True)
    except (OSError, subprocess.SubprocessError):
        raise StopCheck("editor_identity") from None


class Lab:
    def __init__(self, tk, root, options, paths, private, report):
        self.tk, self.root, self.opts = tk, root, options
        self.paths, self.private, self.report = paths, private, report
        self.mic = options.mic_only
        self.plan = ["short", "long"] if self.mic else list(PROMPTS)
        self.started = time.monotonic()
        self.phase = "welcome"
        self.stage = None
        self.child = self.conn = None
        self.pending = b""
        self.status = self.stats = {}
        self.hotkey = False
        self.last_id = None
        self.next_poll = self.last_reply = self.last_toggle = -1000
        self.exit_reason = None
        self.editors = {}
        self.heading, self.help, self.live, self.history = [tk.StringVar() for _ in range(4)]
        self.heading.set("Проверка диктовки  ·  TinyASR")
        self.help.set(
            ("Только микрофон. F8 работает внутри этого окна. Вставка, смена окон "
             "и буфер будут пропущены." if self.mic else
             "Тест заменит содержимое буфера временной строкой. Сохрани важное. "
             "Включи английскую раскладку и используй только окна A и B. "
             "Во время проверки Speak2Type обрабатывает глобальную F8 и вставляет текст.") +
            "\n\nВыбери микрофон в настройках Ubuntu. Звук и текст в отчёт не попадут.")
        self.live.set("Нажми «Начать» или Enter. Для выхода — Esc.")
        width = min(570, max(360, root.winfo_screenwidth() // 2 - 42))
        for key in ("A" if self.mic else "AB"):
            win = root if key == "A" else tk.Toplevel(root)
            win.title(TITLES[key])
            win.geometry(f"{width}x{min(600, root.winfo_screenheight()-110)}"
                         f"+{20 if key == 'A' else width + 50}+44")
            win.configure(bg="#f1f5f9")
            color = "#134e4a" if key == "A" else "#3730a3"
            tk.Label(win, text=f"  {key}    " + ("Микрофон" if self.mic else "Тестовый редактор"),
                     bg=color, fg="white", anchor="w", pady=8, font=("Sans", 14, "bold")).pack(fill="x")
            for var, size, style in ((self.heading, 13, "bold"), (self.help, 11, "normal"),
                                     (self.live, 11, "bold"), (self.history, 10, "normal")):
                tk.Label(win, textvariable=var, justify="left", wraplength=width-40, anchor="w",
                         bg="#f1f5f9", fg=color if style == "bold" else "#1e293b",
                         font=("Sans", size, style)).pack(fill="x", padx=14, pady=5)
            controls = tk.Frame(win, bg="#f1f5f9")
            controls.pack(side="bottom", fill="x", padx=12, pady=12)
            if key == "A":
                self.start_button = tk.Button(controls, text="Начать", command=self.start)
                self.start_button.pack(side="left")
            tk.Button(controls, text="Завершить и сохранить", command=self.cancel).pack(side="right")
            text = tk.Text(win, height=5, width=10, wrap="word", font=("Sans", 12),
                           padx=10, pady=10, undo=False, exportselection=False)
            self.editors[key] = text
            if self.mic:
                text.insert("1.0", "Во время записи здесь отображаются только показатели микрофона.")
                text.configure(state="disabled")
            text.pack(fill="both", expand=True, padx=14, pady=6)
            text.focus_set()
            text.bind("<FocusIn>", lambda e, k=key: self.focus(k))
            # The toplevel bindtag runs after Tk's Text class performed the paste.
            win.bind("<<Paste>>", lambda e, k=key: self.on_paste(k), add="+")
            win.bind("<Escape>", self.cancel)
            win.bind("<Return>", self.start)
            win.bind("<F8>", self.f8)
            win.protocol("WM_DELETE_WINDOW", self.cancel)
        root.report_callback_exception = self.callback_failed
        root.after(50, self.tick)

    def now(self):
        return round((time.monotonic() - self.started) * 1000)

    def cancel(self, *_):
        self.exit_reason = "interrupted"

    def callback_failed(self, exc, value, trace):
        self.exit_reason = value.args[0] if isinstance(value, StopCheck) else "ui_error"
        self.root.quit()

    def start(self, *_):
        if self.phase != "welcome":
            return "break"
        self.start_button.destroy()
        self.phase = "loading"
        self.live.set("Загрузка модели и подключение к микрофону…")
        if not self.mic:
            for editor in self.editors.values():
                identify_editor(editor)
        self.child = start_service(*self.paths, self.private, self.mic, self.opts.lang)
        self.deadline = self.now() + 30000
        return "break"

    def ready(self):
        if not self.plan:
            self.exit_reason = "complete" if not self.mic else "mic_only"
            return
        self.stage = self.plan.pop(0)
        self.target = "B" if self.stage == "long" and not self.mic else "A"
        if not self.mic:
            for editor in self.editors.values():
                editor.delete("1.0", "end")
            self.marker(MARKER)
        self.prompt = PROMPTS[self.stage]
        if self.opts.lang in ("uk", "en") and self.stage != "long":
            self.prompt = {"uk": "Тихого ранку я відчинив вікно і почув спів птахів.",
                           "en": "I opened the window this morning and heard the birds singing."}[self.opts.lang]
        self.trial = []
        self.phase = "ready"
        self.deadline = self.now() + 180000
        self.heading.set(NAMES[self.stage] + "  ·  окно " + self.target)
        self.help.set("Щёлкни в поле " + self.target + " и коротко нажми F8. " +
                      ("После старта перейди в B, затем произнеси фразу." if self.stage == "switch"
                       else "Дождись надписи «Запись».") + "\n\n" + self.prompt)
        self.live.set("Готово к записи. Нажми F8.")
        self.editors[self.target].focus_set()
        emit("READY", self.stage)

    def f8(self, event):
        now = self.now()
        if self.phase in ("ready", "recording") and now - self.last_toggle > 300:
            self.last_toggle = now
            self.log("local_f8", editor="A" if event.widget.winfo_toplevel() == self.root else "B")
            if self.mic:
                self.command("toggle")
        return "break"

    def log(self, kind, **fields):
        item = dict(kind=kind, ms=self.now(), **fields)
        self.report["events"].append(item)
        self.trial.append(item)

    def marker(self, text):
        self.root.clipboard_clear()
        self.root.clipboard_append(text)

    def focus(self, editor):
        if self.phase in ("ready", "recording", "processing"):
            self.log("focus", editor=editor)

    def on_paste(self, editor):
        if self.phase in ("recording", "processing", "finishing"):
            self.log("paste", editor=editor)
            self.editors[editor].see("end")
            if self.stage == "clipboard" and not any(e["kind"] == "replacement" for e in self.trial):
                # Copy after Tk's real paste and before the worker's restore.
                self.marker(REPLACEMENT)
                self.log("replacement")

    def command(self, name):
        self.conn.sendall((json.dumps({"command": name}) + "\n").encode())

    def receive(self):
        try:
            chunk = self.conn.recv(65536)
        except BlockingIOError:
            return
        if not chunk:
            raise StopCheck("ipc_disconnected")
        parts = (self.pending + chunk).split(b"\n")
        self.pending = parts.pop()
        if len(self.pending) > 131072:
            raise StopCheck("ipc_protocol")
        for line in parts:
            packet = json.loads(line)
            if packet.get("event") == "app_event":
                self.event(clean_event(packet["data"], self.now()))
            elif packet.get("event") == "state":
                self.state(packet["data"])
            elif "error" in packet:
                raise StopCheck("ipc_rejected")
            elif "last_event_id" in packet:
                self.hotkey = packet.get("hotkey") == "F8"
            elif "frames" in packet:
                self.stats = numeric(packet, CAPTURE)
                self.last_reply = self.now()
                if len(self.stats) != len(CAPTURE):
                    raise StopCheck("ipc_protocol")
                self.sample()
            elif "provider" in packet:
                self.state(packet)
            else:
                raise StopCheck("ipc_protocol")

    def state(self, data):
        if data.get("provider") != "tinyasr" or data.get("language") != self.opts.lang:
            raise StopCheck("unexpected_engine")
        if data.get("state") not in ("idle", "processing", "listening"):
            raise StopCheck("ipc_protocol")
        state = numeric(data, COUNTERS + ("session_id",))
        if "session_id" not in state:
            raise StopCheck("ipc_protocol")
        self.status = dict(dict.fromkeys(COUNTERS, 0), **state, state=data["state"])
        if data["state"] == "listening" and not self.mic:
            if not self.stage or data.get("focus_window") != TITLES[self.target]:
                title = data.get("focus_window", "")
                self.report["summary"]["target_check"] = (
                    "other_editor" if title in TITLES.values() else
                    "missing_identity" if title == "is_valid failed." or title.startswith("PID:") else "unknown")
                raise StopCheck("unexpected_target")

    def event(self, e):
        ident = e["id"]
        active = self.phase in ("ready", "recording", "processing", "finishing")
        if active and self.last_id is not None and ident != self.last_id + 1:
            self.log("gap")
        self.last_id = ident
        self.report["events"].append(e)
        if active:
            self.trial.append(e)
        if e["kind"] == "recording_started":
            if self.phase != "ready":
                raise StopCheck("unexpected_start")
            self.phase = "recording"
            self.session = e["session_id"]
            self.begin = e["ms"]
            self.notified = False
            self.deadline = self.begin + (self.opts.minutes * 60000 + 60000 if self.stage == "long" else 90000)
            self.help.set(("Сейчас щёлкни в B. Говори только после переключения. "
                           "Программа сама вернёт фокус в A.\n\n" if self.stage == "switch" else "")
                          + self.prompt)
            emit("RECORDING", self.stage)
        elif e["kind"] == "error" and self.phase in ("loading", "ready"):
            raise StopCheck(e.get("error_code", "device_error"))
        elif e["kind"] == "recording_stopped":
            self.phase = "processing"
            self.deadline = self.now() + 60000
            self.live.set("Ожидание последних фрагментов. Не нажимай F8.")
        elif e["kind"] in ("done", "session_failed"):
            self.phase = "finishing"
            self.terminal = self.now()
            self.deadline = self.terminal + 5000
        if "session_id" in e and e["session_id"] != getattr(self, "session", None):
            raise StopCheck("unexpected_session")


    def sample(self):
        if not self.status:
            return
        now = self.now()
        self.report["samples"].append(dict(ms=now, stage=self.stage, **self.status, **self.stats,
                                           **process_sample(self.child.pid)))
        if self.phase == "loading":
            if self.status["state"] != "idle" or self.status["session_id"]:
                raise StopCheck("unexpected_start")
            if self.hotkey or self.mic:
                self.ready()
        elif self.phase == "finishing" and now - self.terminal >= 300:
            if self.status["state"] == "idle" and self.status["session_id"] == self.session:
                self.finish_trial()

    def finish_trial(self):
        sizes, ok = {}, None
        if not self.mic:
            sizes = {k: len(editor.get("1.0", "end-1c").encode("utf-8")) for k, editor in self.editors.items()}
            try:
                ok = self.root.clipboard_get() == (REPLACEMENT if self.stage == "clipboard" else MARKER)
            except self.tk.TclError:
                ok = False
        result = evaluate(self.stage, self.trial, self.status, self.stats, sizes, self.target, ok,
                          self.opts.minutes * 60, self.mic)
        samples = [s for s in self.report["samples"] if s["session_id"] == self.session]
        for k in ("pending_asr", "pending_input", "unread_samples", "rss_kib"):
            result["sampled_peak_" + k] = max(s[k] for s in samples)
        result["session_id"] = self.session
        self.report["results"].append(result)
        emit("RESULT", self.stage, result["result"], *result["issues"])
        self.history.set("   ".join(NAMES[r["stage"]] + " " + r["result"] for r in self.report["results"]))
        self.phase = "pause"
        following = "Следующий шаг" if self.plan else "Сохранение отчёта"
        self.live.set(result["result"] + ". " + following + " через 4 секунды.")
        self.advance = self.now() + 4000

    def refresh(self):
        elapsed = (self.now() - self.begin) // 1000
        left = self.opts.minutes * 60 - elapsed
        action = "Закончив фразу, нажми F8."
        if self.stage == "long":
            if left <= 0 and not self.notified:
                self.notified = True
                self.root.bell()
            action = f"Осталось {left//60}:{left%60:02d}. Продолжай говорить." if left > 0 else "Время вышло. Нажми F8."
        frames = self.stats.get("frames", 0)
        self.live.set(f"Запись {elapsed//60}:{elapsed%60:02d}  ·  аудио {frames / 16000:.1f} с"
                      f"  ·  фрагментов {self.status.get('finished_windows', 0)}\n{action}")

    def step(self):
        if self.phase == "welcome":
            return
        now = self.now()
        if self.child.poll() is not None:
            self.report["summary"]["child_exit"] = self.child.returncode
            raise StopCheck("service_exit")
        if self.phase == "pause":
            if now >= self.advance:
                self.ready()
        elif now > self.deadline:
            if self.phase == "loading" and self.stats and not self.mic and not self.hotkey:
                raise StopCheck("hotkey_disabled")
            raise StopCheck("timeout_" + self.phase)
        if self.conn is None:
            self.conn = connect_owned(self.child.pid)
            if self.conn is None:
                return
            self.last_reply = now
        self.receive()
        if now - self.last_reply > 6000:
            raise StopCheck("ipc_timeout")
        if now >= self.next_poll:
            if self.phase == "loading":
                self.command("get_state")
            self.command("status")
            self.command("capture_stats")
            self.next_poll = now + 250
        if self.phase == "recording":
            self.refresh()

    def tick(self):
        if self.exit_reason:
            self.root.quit()
            return
        try:
            self.step()
        except StopCheck as err:
            self.exit_reason = err.args[0]
        except (OSError, ValueError, KeyError, TypeError):
            self.exit_reason = "ipc_protocol"
        self.root.after(25, self.tick)

    def close(self):
        if self.conn:
            self.conn.close()
        if self.child and self.child.poll() is None:
            self.child.terminate()
            until = time.monotonic() + 6
            # Tk may still own the clipboard required to finish an active paste.
            while self.child.poll() is None and time.monotonic() < until:
                try:
                    self.root.update()
                except self.tk.TclError:
                    break
                time.sleep(.025)
            if self.child.poll() is None:
                self.child.kill()
                self.report["summary"]["forced_shutdown"] = True
            self.child.wait()


ADVICE = {
    "missing_binary": "Собери проект командой make deps build BUILD_TAGS= или распакуй весь комплект.",
    "non_executable": "В папке комплекта выполни chmod u+x ./speak2type и повтори запуск.",
    "missing_models": "В папке models нужны модели из этого же комплекта.",
    "need_tk": "Установи python3-tk и запусти через /usr/bin/python3.",
    "editor_identity": "Не удалось подтвердить принадлежность тестовых окон. Проверь x11-utils.",
    "need_xutils": "Установи x11-utils или используй --mic-only.",
    "need_xclip": "Установи xclip или добавь --mic-only для проверки без вставки.",
    "need_display": "Запусти в графическом сеансе Ubuntu. Для Wayland нужен XWayland для Tk.",
    "already_running": "Закрой Speak2Type и трей, затем повтори запуск. Активный процесс оставлен как есть.",
    "hotkey_disabled": "Проверь сборку с F8 или используй --mic-only.",
    "unexpected_target": "Начинай в указанном поле A или B. Не переключайся в другое приложение.",
    "service_exit": "Проверь зависимости и версию Ubuntu. Для старой системы собери исходники локально.",
    "ipc_rejected": "Обнови сборку Speak2Type и проверь доступ к микрофону.",
    "session_start_failed": "Проверь доступ к микрофону и устройство ввода в настройках Ubuntu.",
    "timeout_ready": "Нет старта. Проверь F8 и Fn или попробуй --mic-only.",
    "run_as_user": "Запускай под своей учётной записью без sudo.",
}


def run(opts, report):
    if sys.platform != "linux" or not os.getuid():
        raise StopCheck("run_as_user")
    here = Path(__file__).resolve().parent
    portable = (here / "speak2type").is_file()
    base = here if portable else here.parent
    binary = here / "speak2type" if portable else base / "bin" / "speak2type"
    if not binary.is_file():
        raise StopCheck("missing_binary")
    if not os.access(binary, os.X_OK):
        raise StopCheck("non_executable")
    report["summary"]["binary_sha256"] = hashlib.sha256(binary.read_bytes()).hexdigest()
    models = ("en-ru-uk.tzf", "silero_vad.onnx", "tinylid.bin")
    if not all((base / "models" / name).is_file() for name in models):
        raise StopCheck("missing_models")
    if not opts.mic_only and not all(shutil.which(cmd) for cmd in ("xwininfo", "xprop")):
        raise StopCheck("need_xutils")
    if not opts.mic_only and not shutil.which("xclip"):
        raise StopCheck("need_xclip")
    try:
        import tkinter as tk
    except ImportError:
        raise StopCheck("need_tk") from None
    try:
        root = tk.Tk()
    except tk.TclError:
        raise StopCheck("need_display") from None
    with tempfile.TemporaryDirectory(prefix="s2t-check-") as private:
        lab = Lab(tk, root, opts, (base, binary), private, report)
        for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
            signal.signal(sig, lab.cancel)
        try:
            root.mainloop()
        finally:
            report["summary"]["last_phase"] = lab.phase
            report["summary"]["last_stage"] = lab.stage
            lab.close()
            root.destroy()
        return lab.exit_reason or "interrupted"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--minutes", default=10, type=int, help="Длительность последнего этапа, 1–120 минут")
    parser.add_argument("--lang", choices=("ru", "uk", "en", "auto"), default="ru")
    parser.add_argument("--mic-only", action="store_true", help="Без глобальной F8, фокуса и вставки")
    parser.add_argument("--output", type=Path, default=Path.cwd(), help="Каталог для ZIP")
    opts = parser.parse_args()
    if not 1 <= opts.minutes <= 120:
        parser.error("--minutes от 1 до 120")
    os.umask(0o077)
    try:
        opts.output.mkdir(parents=True, exist_ok=True)
        with tempfile.NamedTemporaryFile(dir=opts.output):
            pass
    except OSError:
        parser.error('Нет доступа к папке отчёта. Добавь --output "$HOME"')
    mode = os.getenv("XDG_SESSION_TYPE", "").lower()
    if os.getenv("WAYLAND_DISPLAY"):
        mode = "wayland"
    if mode != "x11":
        opts.mic_only = True
    os_info = platform.freedesktop_os_release() if hasattr(platform, "freedesktop_os_release") else {}
    summary = dict(schema=1, session=mode if mode in ("x11", "wayland") else "unknown",
                   language=opts.lang, minutes=opts.minutes, mic_only=opts.mic_only,
                   ubuntu=os_info.get("VERSION_ID") if os_info.get("ID") == "ubuntu" else None,
                   cpu_count=os.cpu_count(), arch=platform.machine(), kernel=platform.release().split("-")[0])
    report = dict(summary=summary, results=[], events=[], samples=[])
    emit("Режим:", "только микрофон" if opts.mic_only else "X11, два окна и глобальная F8")
    try:
        reason = run(opts, report)
    except StopCheck as err:
        reason = err.args[0]
    except KeyboardInterrupt:
        reason = "interrupted"
    except Exception as err:
        reason = "script_error"
        summary["exception"] = type(err).__name__
    summary["reason"] = reason
    passed = (reason in ("complete", "mic_only") and not summary.get("forced_shutdown")
              and len(report["results"]) == (2 if opts.mic_only else 4)
              and all(r["result"] == "PASS" for r in report["results"]))
    summary["result"] = ("MIC_ONLY" if opts.mic_only else "PASS") if passed else "CHECK"
    emit("Итог:", summary["result"], reason, summary.get("target_check", ""), ADVICE.get(reason, ""))
    emit("Архив для анализа:", write_report(report, opts.output).resolve())
    if reason == "interrupted":
        return 130
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())
