# Changelog

## Unreleased

- Count voice and silence thresholds in samples, commit each finished phrase immediately and drain ordered input before starting a new recording. Track window outcomes and report incomplete sessions.
- Switched local dictation to TinyASR with offline language detection for English, Russian and Ukrainian. Source builds now require stable Rust with Cargo (2024 edition). Run `make deps` and `make build` after updating.
- Made whisper.cpp optional. Use `make WITH_WHISPER=1 deps build` and `--asr-provider whisper` to retain it. See [configuration migration](USAGE.md#upgrading-from-whisper) for the legacy `local` provider.
- Go analysis targets now pass `BUILD_TAGS` through to `go test`, `go vet`, `staticcheck`, and `govulncheck`.
- Added macOS nohook build support in dependency scripts, Makefile, runtime ONNX lookup, and CI.
- Release bundles now include project and third-party license files.
- Documented model provenance, SHA256 pins, and first-run `make deps` requirement.
- Added third-party license attribution for Silero VAD, Whisper, whisper.cpp, and ONNX Runtime.
- Corrected the Silero VAD download to use v6.2 with the existing checksum. The legacy v4 model remains available for capture.
- Pinned native dependency download scripts and whisper.cpp source sync.
- Added MIT license and GitHub Actions Linux CI workflow.
- Repository hygiene: ignore generated binaries, downloaded models, local config, IDE files, and WAV fixtures.
- Linux MVP: event-driven UX loop with tray + notifications.
- systemd user service `enable`/`disable` commands.
- AppImage packaging script and portable bundle artifact.

## 0.9.0
- Initial public release.
