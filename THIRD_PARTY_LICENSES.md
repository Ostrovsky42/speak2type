# Third-Party Licenses

Speak2Type is licensed under the MIT License. The project also depends on third-party open-source components and model artifacts. Their copyright notices and license terms must be preserved when redistributing source or release artifacts.

## TinyASR and TinyLID

- Upstream: https://github.com/dkaraush/tinyasr/tree/c2e03f26442ab2e4b9e14c3919a85eede2f86d84
- License: Apache License 2.0, reproduced in `LICENSE.tinyasr` in binary distributions.
- Used artifacts: statically linked TinyASR C API and the uncompressed `en-ru-uk.tzf` and `tinylid.bin` models.
- Training data attribution: [YODAS v3](https://huggingface.co/datasets/espnet/yodas3), ESPnet, CC BY 3.0. See the dataset card for individual sources.

## Silero VAD

- Project: Silero VAD
- Upstream: https://github.com/snakers4/silero-vad
- Copyright (c) 2020-present Silero Team
- License: MIT License
- Used artifacts:
  - `models/silero_vad.onnx` from `snakers4/silero-vad` tag `v6.2`
  - `models/silero_vad_v4.onnx` from `snakers4/silero-vad` tag `v4.0`

## Whisper (optional)

- Project: Whisper
- Upstream: https://github.com/openai/whisper
- Copyright: OpenAI
- License: MIT License
- Used artifacts: Whisper model weights converted to GGML format for whisper.cpp compatibility.

## whisper.cpp and ggml (optional)

- Project: whisper.cpp / ggml
- Upstream: https://github.com/ggerganov/whisper.cpp
- Copyright: Georgi Gerganov and contributors
- License: MIT License
- Used for: native ASR runtime and Go bindings.

## ONNX Runtime

- Project: ONNX Runtime
- Upstream: https://github.com/microsoft/onnxruntime
- Copyright: Microsoft Corporation
- License: MIT License
- Used for: Silero VAD ONNX inference runtime.

## Release Packaging Note

Binary release artifacts should include this file, `LICENSE`, and `LICENSE.tinyasr` alongside the executable, bundled libraries, and model files.
