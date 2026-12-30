# Architecture Notes

## Local recognition

1. The capture pipeline runs Silero VAD through ONNX Runtime. Its gate sends speech windows to the ASR service as 16 kHz mono float32 PCM.
2. In `auto` mode, TinyLID selects one language for the window from the languages available in the loaded pack. A fixed `--lang` skips detection. The default pack supports `en`, `ru` and `uk`.
3. The Go provider calls the [TinyASR C API](https://github.com/dkaraush/tinyasr/blob/c2e03f26442ab2e4b9e14c3919a85eede2f86d84/include/tinyasr.h) through cgo. It uses the full-context file decoder for each window and passes `--asr-prompt` as context for recognition. TinyASR also reads `models/silero_vad.onnx` for its internal speech detector. The legacy v4 capture model is incompatible with this decoder.
4. The provider joins words using decoder spacing flags. Each disjoint window is final. The merger holds the latest window until the next result or stop and preserves intentional repetitions. Only rolling hypotheses may use overlap correction. The current integration omits word timestamps and TinyPar paragraph formatting.

The default build includes TinyASR. The optional `WITH_WHISPER=1` build adds whisper.cpp through its Go bindings. Both use the same ASR service interface. OpenAI and Groq require explicit provider selection. Local errors never trigger a cloud retry. Provider and language changes take the recording lock and require idle state with no pending recognition. The tray reads the active provider from the daemon.

## Model provenance

`make deps` builds the native library and installs the runtime models outside Git. TinyASR sources, `models/en-ru-uk.tzf.gz` and `models/tinylid.bin.gz` come from [dkaraush/tinyasr at c2e03f2](https://github.com/dkaraush/tinyasr/tree/c2e03f26442ab2e4b9e14c3919a85eede2f86d84). A sparse checkout pins both compressed model files to Git objects in that revision. The decoder reads the unpacked `.tzf` and `.bin` files. The table lists SHA-256 checksums for other downloads and the source revision for optional whisper.cpp.

| Artifact | Source | Pin | Verification |
| :--- | :--- | :--- | :--- |
| `models/silero_vad.onnx` | `https://raw.githubusercontent.com/snakers4/silero-vad/v6.2/src/silero_vad/data/silero_vad.onnx` | `v6.2` | `1a153a22f4509e292a94e67d6f9b85e8deb25b4988682b7e174c65279d8788e3` |
| `models/silero_vad_v4.onnx` | `https://raw.githubusercontent.com/snakers4/silero-vad/v4.0/files/silero_vad.onnx` | `v4.0` | `a35ebf52fd3ce5f1469b2a36158dba761bc47b973ea3382b3186ca15b1f5af28` |
| `models/ggml-base.bin` (optional) | `https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-base.bin` | `main` | `60ed5bc3dd14eea856493d334349b405782ddcaf0028d4b5df4088345fba2efe` |
| `third_party/lib/libonnxruntime.so.1.20.0` | `https://github.com/microsoft/onnxruntime/releases/download/v1.20.0/onnxruntime-linux-x64-1.20.0.tgz` | `1.20.0` | `6097fe8cedc8b5b3c8e107e9c2acf04eb50f58f0f045e3d7c5c50ead38112c72` |
| `third_party/lib/libonnxruntime.dylib` (macOS x86_64) | `https://github.com/microsoft/onnxruntime/releases/download/v1.20.0/onnxruntime-osx-x86_64-1.20.0.tgz` | `1.20.0` | dylib: `542ffd4568821088ff3e42a3aa19c37dbbd73b522bfe58505520de332e581b4d`; archive: `d28e603b47b74050f2c30a7069bf3fb371cfba7205d7771f22cabc7b02953757` |
| `third_party/lib/libonnxruntime.dylib` (macOS arm64) | `https://github.com/microsoft/onnxruntime/releases/download/v1.20.0/onnxruntime-osx-arm64-1.20.0.tgz` | `1.20.0` | dylib: `d8be733cb8dd097cfe2b21e069a7462b5ff561625141d9c4b98d866f15bfb852`; archive: `2bcfaafa9ff0a3a94f78e3af2f135ffde5bb2d79b08e83a50dbc450b0d20ddae` |
| `third_party/whisper.cpp` (optional) | `https://github.com/ggerganov/whisper.cpp.git` | `19ceec8eac980403b714d603e5ca31653cd42a3f` | Git commit pin |

## Smoke tests

`make test-speech` downloads three checksum-pinned PCM recordings to the ignored `testdata/tinyasr/` directory. CI tests the native service with explicit language and `auto` for each file. The test checks two words per clip. It does not estimate corpus word error rate, microphone latency or clipboard latency.

- English uses the [whisper.cpp JFK sample](https://github.com/ggml-org/whisper.cpp/blob/19ceec8eac980403b714d603e5ca31653cd42a3f/samples/jfk.wav).
- Russian uses the [DeepSpeech smoke sample and transcript](https://github.com/mozilla/DeepSpeech/tree/6913ae817bc09159c64def7f130708682c197ba3/data/smoke_test/russian_sample_data).
- Ukrainian uses [Common Voice 10 clip 2023 via GMST](https://github.com/ShkarupyloMaksym/GMST/blob/0a5ff5906797f2b12182376ea5f8695c3e2c6066/tests/fixtures/README.md) (CC0).
