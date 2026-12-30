# Speak2Type

Modular, highly concurrent pipeline for voice input (VAD -> ASR -> Text Stabilization -> Processing) in Go.
Designed for Linux (X11-first) and macOS with platform-specific input backends.

## Features

- **Robust VAD**: Silero VAD v6.2 (ONNX) preserves state across capture frames.
- **Offline dictation** with Telegram's TinyASR and local language detection for English, Russian and Ukrainian. You can also build with whisper.cpp or explicitly select OpenAI or Groq.
- **Dictation** keeps repeated words and sentences in separate speech windows.
- **Reliable Injection**: Clipboard-based text insertion with target-window capture and focus restore.
- **Diagnostics**: Built-in `doctor` command for environment verification.

## Docs

- **Install**: `INSTALL.md`
- **Usage**: `USAGE.md`
- **Release**: `RELEASE.md`
- **Contributing**: `CONTRIBUTING.md`
- **Changelog**: `CHANGELOG.md`
- **Architecture notes**: `docs/architecture.md`
- **License**: `LICENSE`
- **Third-party licenses**: `THIRD_PARTY_LICENSES.md`


## Local speech recognition

The default build uses [TinyASR](https://github.com/dkaraush/tinyasr). After setup, audio stays on your device unless you select a cloud provider. Speak2Type never switches to a cloud service on a local error.

The bundled language pack covers `en`, `ru` and `uk`. TinyLID chooses one language per recognition window. For short commands, set the language explicitly with `--lang ru`, `--lang uk` or `--lang en`. Speak2Type pastes plain text with punctuation. It does not export word timestamps or run TinyPar for paragraph formatting.

## ⚡ Quick Start

### 1. Prerequisites

- Install Go as specified in `go.mod` and [stable Rust with Cargo](https://rustup.rs/) supporting the 2024 edition. Source builds also need Git 2.34 or later for sparse checkout.
- **Linux**: X11 is recommended for reliable text injection. Wayland key simulation remains experimental and is disabled by default unless `--force-wayland-inject` is used.
- **macOS**: Microphone and Accessibility permissions are required for capture and text injection.

**Install System Dependencies (Ubuntu/Debian):**
```bash
sudo apt-get update
sudo apt-get install -y build-essential pkg-config git curl gzip libasound2-dev \
    libx11-dev libx11-xcb-dev libxtst-dev libpng-dev xclip
```

### 2. Setup & Build

Run these commands from the repository root. `make deps` downloads the models and ONNX Runtime and builds the native TinyASR library.

```bash
make deps
make build
make doctor
```

Binaries will be placed in `./bin/`.

### 3. Usage

**Local dictation**

```bash
./bin/speak2type run --asr-provider tinyasr --lang ru
```

In tray builds, `run` starts the background daemon and opens the tray UI. Running the binary without arguments prints CLI usage/info.

**Optional Whisper support**

To keep both local engines available, install CMake and build with `WITH_WHISPER=1`. See [existing configuration files](USAGE.md#upgrading-from-whisper) for how the old `local` setting is handled.

```bash
make WITH_WHISPER=1 deps build
./bin/speak2type run --asr-provider whisper --asr-model models/ggml-base.bin --lang ru
```

**Cloud ASR providers**

Set `OPENAI_API_KEY` or `GROQ_API_KEY` before running the corresponding command.

```bash
./bin/speak2type run --asr-provider openai --asr-cloud-model gpt-4o-mini-transcribe
./bin/speak2type run --asr-provider groq --asr-cloud-model whisper-large-v3-turbo
```
The tray shows the active provider. Switch while idle. Saving a key does not enable cloud transcription. A provider selected on the command line stays fixed until restart.

**Verify System:**
```bash
./bin/speak2type doctor
```

**Verify Text Injection (Sniper Mode):**
```bash
./bin/speak2type inject-test -text "Привет!" -delay-ms 3000
# Focus a text field. The tool will paste text and restore your clipboard.
```

**Enable Autostart (systemd user service):**
```bash
./bin/speak2type enable
```

### ⌨️ Global Hotkeys
- **F8**: Toggle Recording (Start/Stop)
- **Enter** (in terminal): Toggle Recording

### ⚠️ Limitations & Risks

1. **Wayland**: Text injection is **experimental** on Wayland and disabled by default. Use X11 for Linux reliability.
2. **macOS Permissions**: Grant Microphone and Accessibility permissions before using capture or injection.
3. **Clipboard Injection**:
   - We use paste shortcut simulation (`Ctrl+V` / `Cmd+V`). Apps that block paste will not work.
   - **Race Conditions**: If you copy something exactly when Speak2Type pastes, clipboard restore may capture inconsistent state.
   - **Focus Guard**: The app captures the active target window at recording start and restores focus before paste. If the target cannot be restored, injection is blocked.
   - **Privacy**: The clipboard is briefly used. We attempt to restore it, but crashes might leave the clipboard with the injected text.

**Debug VAD (Silence Issue?):**
```bash
./scripts/run_vad.sh -device-index 0 -debug-rms
```

---

## 🛠️ Troubleshooting

### Input Injection Fails / Types Gibberish
- **Cause**: Direct key-code typing is unreliable across layouts and OSes.
- **Fix**: Speak2Type uses clipboard paste by default through the platform input backend.
- **Focus Guard**: Start recording from the target application with F8. If recording is started from tray, the tray/menu may be captured instead of the editor.
- **Wayland**: If `make doctor` shows "Session Type: wayland", injection is experimental. Switch to X11 for reliability.
- **macOS**: Confirm Accessibility permission in System Settings if paste does not happen.

### Cloud ASR Fails
- **OpenAI**: set `OPENAI_API_KEY` or override with `--asr-api-key-env`.
- **Groq**: set `GROQ_API_KEY` or override with `--asr-api-key-env`.
- Use `--asr-timeout 10s` to tune network timeout for short command dictation.

### `libonnxruntime.so` not found
- Run `make doctor`. It will tell you exactly where it expects the library.
- Ensure you ran `make deps`.

### `VAD always SILENCE`
- Check that `models/silero_vad.onnx` is present. The legacy v4 file cannot be used as TinyASR’s internal VAD.
- Provide more gain: `./scripts/run_vad.sh -gain 5.0`

---

## 🏗️ Development

**Run Tests:**
```bash
make test
make test-speech
```

See [Architecture Notes](docs/architecture.md) for the native API and model sources.
