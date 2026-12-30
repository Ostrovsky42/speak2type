#!/bin/bash
# Usage: source scripts/setup_env.sh (for IDEs and direct Go commands).
PROJECT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LIB_DIR="$PROJECT_ROOT/third_party/lib"
WHISPER_ROOT="$PROJECT_ROOT/third_party/whisper.cpp"

if [ ! -f "$LIB_DIR/libtinyasr.a" ]; then
    echo "TinyASR not found. Run 'make deps' first." >&2
    return 1
fi

export CGO_CFLAGS=""
export CGO_LDFLAGS="-L$LIB_DIR -lonnxruntime"
if [ "${WITH_WHISPER:-0}" = "1" ]; then
    if [ ! -f "$WHISPER_ROOT/include/whisper.h" ]; then
        echo "whisper.cpp not found. Run 'make WITH_WHISPER=1 deps' first." >&2
        return 1
    fi
    export GOFLAGS="${GOFLAGS:+$GOFLAGS }-tags=tinyasr"
    export CGO_CFLAGS="-I$WHISPER_ROOT/include -I$WHISPER_ROOT/ggml/include"
    export CGO_LDFLAGS="$CGO_LDFLAGS -lwhisper -lggml -lggml-base -lggml-cpu"
else
    export GOFLAGS="${GOFLAGS:+$GOFLAGS }-tags=tinyasr,no_whisper"
fi

export LD_LIBRARY_PATH="$LIB_DIR${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
export DYLD_LIBRARY_PATH="$LIB_DIR${DYLD_LIBRARY_PATH:+:$DYLD_LIBRARY_PATH}"
echo "Speak2Type build environment ready ($GOFLAGS)."
