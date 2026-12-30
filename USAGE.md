# Speak2Type User Guide 📖

Welcome to **Speak2Type**, a professional voice input tool for Linux and macOS, optimized for speed, precision, and the Russian language.

## 🚀 Getting Started

Speak2Type operates on a **Client-Server model**:
1.  **The Daemon** (`speak2type run`): The "Brain". Runs in the background, handles audio, VAD, and ASR.
2.  **The Clients** (`speak2type tray` or `speak2type status`): The "Controls". Communicate with the daemon via Unix Sockets.

### Quick Start
```bash
# Tray build: start the daemon and tray UI
speak2type run
```

Running `speak2type` without arguments prints CLI usage/info. For daemon-only startup, use `speak2type run --daemon`.

---

## 🎭 Operation Profiles

Select a profile while idle. Both profiles insert each complete speech window as soon as recognition finishes. They keep the microphone running until you stop. The thresholds count recorded audio even when the CPU or desktop is busy.

| Profile | Speech onset | Trailing silence | Start probability |
| --- | ---: | ---: | ---: |
| Dictation (default) | 300 ms | 500 ms | 0.50 |
| Commands | 200 ms | 350 ms | 0.55 |

The Dictation profile reads `vad.threshold`, `vad.min_speech_duration_ms` and `vad.min_silence_duration_ms` at startup. Restart to apply changes. Durations accept 0 to 7000 ms. The gate works on full 32 ms frames, so transitions round up to a frame boundary. Silero must be enabled.

The editor captured at recording start stays the target through the last paste. While the status is Processing, pending recognition and input finish before a new recording can start. A failed input suspends automatic pasting for the remainder of that recording. If you see an error, verify the text before repeating a phrase. To check recognition without touching the clipboard, run `./bin/speak2type run --asr-provider tinyasr --dry-run` in the foreground.

---

## 🛠️ CLI Reference

| Command | Description |
| :--- | :--- |
| `speak2type run` | In tray builds: start daemon + tray UI. In non-tray builds: start in foreground. |
| `speak2type run --daemon` | Start daemon only as a background service. |
| `speak2type stop` | Terminate the running daemon safely. |
| `speak2type status` | Check if daemon is alive & current state. |
| `speak2type tray` | Launch the Systray UI (requires Gtk/AppIndicator). |
| `speak2type doctor` | Comprehensive system health check. |
| `speak2type version` | Show version info. |
| `speak2type enable` | Install and enable systemd user service. |
| `speak2type disable` | Disable systemd user service. |

`speak2type --version` is a shortcut for the version output.

Log level (run flag):
```bash
speak2type run --log-level warn
```

### Offline dictation

TinyASR is the default provider. Run one command at a time and stop the previous session before switching.

```bash
speak2type run --asr-provider tinyasr --lang auto
speak2type run --asr-provider tinyasr --lang ru --asr-prompt "PostgreSQL, Kubernetes, Speak2Type"
speak2type run --asr-provider tinyasr --lang uk --asr-model models/en-ru-uk.tzf
```

The default pack supports Russian (`ru`), Ukrainian (`uk`) and English (`en`). In `auto` mode, TinyLID selects one language for each audio window. If it guesses the wrong language for a short phrase, specify `--lang`. Use `--asr-prompt` to suggest names and technical terms to the local decoder. The terms are hints and may still be misrecognized.

TinyASR uses an unpacked `.tzf` file. Specifying `--asr-model` alone selects a local engine even if a cloud provider is saved. A `.bin` selects Whisper. A `.tzf` selects TinyASR. To change providers from the tray, start without either `--asr-provider` or `--asr-model`. `--asr-model` selects the speech model, while `--model` selects the voice activity detector. The output is plain text with punctuation, without word timestamps or automatic paragraph breaks.

### Upgrading from Whisper

Run `make deps` and `make build` after updating. Existing configurations with `asr.provider` set to `local` and the former default `models/ggml-base.bin` now use TinyASR. A custom GGML path with `local` continues to select Whisper. To migrate a custom configuration, set `provider` to `tinyasr` and `model_path` to `models/en-ru-uk.tzf` as in the example below.

To keep using Whisper, [build both engines](INSTALL.md#optional-whisper-build) and explicitly select `whisper`.

```bash
speak2type run --asr-provider whisper --asr-model models/ggml-base.bin --lang ru
```

### Cloud ASR providers

Selecting OpenAI or Groq sends audio to that provider. A local recognition error never triggers an automatic cloud retry. Set `OPENAI_API_KEY` or `GROQ_API_KEY` in your shell before running the corresponding command.

```bash
speak2type run --asr-provider openai --asr-cloud-model gpt-4o-mini-transcribe
speak2type run --asr-provider groq --asr-cloud-model whisper-large-v3-turbo
```

Useful cloud flags:
```bash
speak2type run --asr-provider groq --asr-timeout 10s --asr-prompt "Russian technical dictation"
```

The tray menu can save the ASR provider and separate OpenAI/Groq API keys under `ASR Provider`. Keys saved from tray are stored as plaintext in `~/.config/speak2type/config.json`. Saving a key leaves the active provider unchanged. Switch providers and languages only while idle. With `--asr-provider`, restart without that flag to allow tray selection.

---

## ⚙️ Configuration & Customization

### Config File
Speak2Type uses a JSON config file:

- `~/.config/speak2type/config.json` (Linux)
- `~/Library/Application Support/speak2type/config.json` (macOS)

Example:
```json
{
  "session": {
    "hotkey": "f8"
  },
  "asr": {
    "provider": "tinyasr",
    "model_path": "models/en-ru-uk.tzf",
    "language_mode": "auto",
    "model": "",
    "openai_api_key": "",
    "groq_api_key": "",
    "api_key_env": "",
    "timeout_seconds": 30
  },
  "notifications": {
    "errors": true,
    "done": false,
    "recording": false
  },
  "logging": {
    "level": "info"
  }
}
```

### Environment Variables
Speak2Type respects XDG standards. You can also override behaviors via env vars:

- `XDG_RUNTIME_DIR`: Location of the IPC socket (`/speak2type/speak2type.sock`).
- `XDG_STATE_HOME`: Location of logs (`/speak2type/speak2type.log`).
- `DISPLAY` / `XAUTHORITY`: Required for Linux X11 global hotkeys and text injection.
- `WAYLAND_DISPLAY`: Wayland key simulation remains experimental and is disabled by default.
- macOS Microphone permission: Required for audio capture.
- macOS Accessibility permission: Required for input simulation.
- `OPENAI_API_KEY`: Used by `asr.provider=openai` unless `asr.openai_api_key` is set, or `asr.api_key_env` / `--asr-api-key-env` points elsewhere.
- `GROQ_API_KEY`: Used by `asr.provider=groq` unless `asr.groq_api_key` is set, or `asr.api_key_env` / `--asr-api-key-env` points elsewhere.

### Service Integration
To run Speak2Type automatically on login, use:
```bash
speak2type enable
```
This creates a systemd user unit at `~/.config/systemd/user/speak2type.service`.
To disable autostart:
```bash
speak2type disable
```

---

## 🩺 Troubleshooting

If Speak2Type isn't responding:
1.  **Run Doctor**: `speak2type doctor` will point out missing libraries or audio issues.
2.  **Check Logs**: `tail -f ~/.local/state/speak2type/speak2type.log`.
3.  **Restart**: `speak2type stop && speak2type run`.

> [!TIP]
> **Focused Paste**: Start recording from the target application with F8. Speak2Type captures that window and restores focus before paste. Starting from the tray menu can capture the tray/menu instead.
>
> **Wayland Support**: In Wayland sessions, global hotkeys and simulated paste may be limited. We recommend X11 for the best Linux injection experience.

---
*Speak2Type — Speak, don't type.* 🎤✨

## Ubuntu microphone and desktop check

See the [Ubuntu field test](docs/ubuntu-check.ru.md) for a guided TinyASR microphone, window focus, clipboard and sustained dictation check. Run `/usr/bin/python3 scripts/ubuntu_check.py --minutes 10` after building with X11 hooks. Wayland uses microphone-only mode.
