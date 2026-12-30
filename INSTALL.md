# Install

This guide covers building and running Speak2Type on Linux and macOS.

## Release Install

### Linux AppImage
```bash
chmod +x Speak2Type-x86_64.AppImage
./Speak2Type-x86_64.AppImage run
```

To enable autostart, place the AppImage in a stable path and run:
```bash
./Speak2Type-x86_64.AppImage enable
```
To disable autostart:
```bash
./Speak2Type-x86_64.AppImage disable
```

### macOS tarball
```bash
mkdir -p speak2type
tar -xzf speak2type-*-darwin-"$(uname -m)".tar.gz -C speak2type
cd speak2type
./speak2type run
```

Grant Microphone and Accessibility permissions when macOS prompts for them. Systemd autostart is Linux-only.

## Prerequisites

- Source builds require the Go toolchain specified in `go.mod`, a C compiler, Make, Git 2.34 or later, curl, gzip and [stable Rust with Cargo](https://rustup.rs/) supporting Rust 2024. Prebuilt binaries do not require Rust.
- **Linux**: X11 is recommended for reliable text injection. Wayland key simulation remains experimental and is disabled by default unless `--force-wayland-inject` is used.
- **macOS**: Microphone and Accessibility permissions are required for capture and text injection.

### System Dependencies (Ubuntu/Debian)
```bash
sudo apt-get update
sudo apt-get install -y build-essential pkg-config git curl gzip libasound2-dev \
    libx11-dev libx11-xcb-dev libxtst-dev libpng-dev xclip
```

## Build

```bash
go version
rustc --version
cargo --version
make deps
make build
make doctor
```

Run these commands from the repository root, including when upgrading an existing Whisper installation. `make deps` needs network access to fetch the pinned TinyASR sources and models, Silero VAD and ONNX Runtime. It compiles TinyASR with Cargo. `make build` creates `./bin/speak2type`.

Local dictation uses `models/en-ru-uk.tzf` and `models/silero_vad.onnx`. Automatic language selection also requires `models/tinylid.bin`. Keep the unpacked model files available at runtime.

## Run

```bash
./bin/speak2type run --asr-provider tinyasr --lang auto
```

## Optional Whisper build

To build both local engines, install CMake and include `WITH_WHISPER=1` when fetching dependencies and building. This adds whisper.cpp and its base GGML model. TinyASR remains the default.

```bash
make WITH_WHISPER=1 deps build
./bin/speak2type run --asr-provider whisper --asr-model models/ggml-base.bin --lang ru
```

See [Upgrading from Whisper](USAGE.md#upgrading-from-whisper) if you already have a configuration file.

## Cloud ASR Providers

Set `OPENAI_API_KEY` or `GROQ_API_KEY` in your shell for the chosen provider.

```bash
./bin/speak2type run --asr-provider openai --asr-cloud-model gpt-4o-mini-transcribe
./bin/speak2type run --asr-provider groq --asr-cloud-model whisper-large-v3-turbo
```

Use `--asr-api-key-env CUSTOM_ENV` if your key is stored under a different environment variable. In tray builds, use `ASR Provider` while idle. Saving a key and selecting a provider are separate actions.

## Install as a User Service (systemd)

```bash
speak2type enable
```

## Troubleshooting

- Run `./bin/speak2type doctor` to validate dependencies and environment.
- Logs: `~/.local/state/speak2type/speak2type.log`


## macOS Build Notes

The macOS build path is supported for development and CI. Use `nohook` when building in headless environments or without global hotkey support:

```bash
brew install pkg-config
make deps
make build BUILD_TAGS=nohook
```

Runtime audio capture requires Microphone permission. Runtime input simulation requires Accessibility permission and is not part of the headless CI contract.
