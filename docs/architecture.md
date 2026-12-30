# Architecture Notes

## Local recognition

1. The capture pipeline runs Silero VAD through ONNX Runtime. Its gate sends speech windows to the ASR service as 16 kHz mono float32 PCM.
2. In `auto` mode, TinyLID selects one language for the window from the languages available in the loaded pack. A fixed `--lang` skips detection. The default pack supports `en`, `ru` and `uk`.
3. The Go provider calls the [TinyASR C API](https://github.com/dkaraush/tinyasr/blob/c2e03f26442ab2e4b9e14c3919a85eede2f86d84/include/tinyasr.h) through cgo. It uses the full-context file decoder for each window and passes `--asr-prompt` as context for recognition. TinyASR also reads `models/silero_vad.onnx` for its internal speech detector. The legacy v4 capture model is incompatible with this decoder.
4. The provider joins words using decoder spacing flags. Each disjoint window is final. The merger commits each complete window immediately and preserves intentional repetitions. Only rolling hypotheses may use overlap correction. The current integration omits word timestamps and TinyPar paragraph formatting.

The default build includes TinyASR. The optional `WITH_WHISPER=1` build adds whisper.cpp through its Go bindings. Both use the same ASR service interface. OpenAI and Groq require explicit provider selection. Local errors never trigger a cloud retry. Provider and language changes take the recording lock and require idle state with no pending recognition. The tray reads the active provider from the daemon.

## Recording lifecycle

- Gate durations use the sample count at 16 kHz. Each full 512-sample frame takes the same path whether read live or drained on stop. A final partial frame can extend speech. On a missed onset, a whole-session fallback is limited to 30 seconds and reports truncation. It never replays a submitted window.
- Recognition uses a single FIFO worker. During live capture a full queue evicts the oldest of three waiting windows and reports its identity to the session. After Stop, the remaining PCM is bounded by the capture ring. The coordinator feeds it to VAD only when both recognition and paste have room, resuming on every completion. Every recording gets a process-local session ID. Window IDs count from one within that recording. The coordinator ignores duplicate and stale results. Unexpected reordering is a failure.
- One input worker serializes focus, clipboard and shortcut operations. At most eight phrases including the active paste can be outstanding. Overflow marks the session incomplete. A clipboard or focus failure suspends further automatic input for that recording. Only the input worker waits for the desktop. On process shutdown pending work is cancelled. A shortcut already sent still gets time to finish and restore the clipboard.
- Stop enters Processing. Once all recognition results and input jobs have an outcome, the session emits either `done` or `session_failed`, then returns to Idle. Idle is readiness for the next recording. The first error code stays in `status.last_error` until a new recording starts. Hard failures and intentional silence have different per-window outcomes. `input_complete` means the configured injector returned success, including diagnostic dry runs. It cannot confirm that an external editor actually accepted a keystroke.
- The IPC `status` reply includes `session_id`, `window_count`, `finished_windows`, `failed_windows`, `pending_asr` and `pending_input` (zero pending fields may be omitted). At stable observation points, total windows equal finished plus both pending counts. Detailed `window_finished` events carry both IDs and an outcome, without recognized text. Event subscriptions are bounded. Use the status snapshot after reconnecting.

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


## Exercising the pipeline and measuring recognition

`make test-speech` also sends each fixture through the session coordinator with a real Silero gate and TinyASR, replacing the physical microphone and desktop editor with in-memory endpoints. It checks that VAD cropped the signal, the expected keyword was pasted once, and all pending work finished. Deterministic session tests alternate 100 live and stop-time drains, stall input, and simulate overload, cancellation, errors and stale replies.

For a small reproducible comparison on the same machine, run

```sh
make WITH_WHISPER=1 deps compare-asr
```

The comparison uses fixed languages, a fresh model per clip, one warmup and 20 timed passes per clip and engine. Set `SPEAK2TYPE_COMPARE_RUNS` to change the count. Each p95 uses nearest rank over raw submit-to-result times. Model loading, external VAD, desktop input and capture are outside the timer. Combined p95 pools three different clip lengths. WER uses word-level Levenshtein edits on the first timed transcript of each clip, divided by the total reference word count. Unicode letters and digits are lowercased and punctuation separates words. There are just 37 reference words across three clips. Repetition increases the number of latency samples only. This is a smoke comparison, not a language accuracy benchmark.
