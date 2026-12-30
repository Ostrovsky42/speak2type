# Speak2Type Makefile (Strict Production)

.PHONY: all build clean deps models test vet staticcheck govulncheck ci-check aid doctor check-env appimage release dist dist-tray

# Paths
PROJECT_ROOT := $(shell pwd)
LIB_DIR := $(PROJECT_ROOT)/third_party/lib
TINYASR_DIR := $(PROJECT_ROOT)/third_party/tinyasr
WITH_WHISPER ?= 0
WHISPER_DIR := $(PROJECT_ROOT)/third_party/whisper.cpp
MODELS_DIR := $(PROJECT_ROOT)/models
VERSION := $(shell cat VERSION)
VERSION_PKG := github.com/Ostrovsky42/speak2type/internal/version.Version
WHISPER_CPP_REF ?= 19ceec8eac980403b714d603e5ca31653cd42a3f
ONNX_VERSION ?= 1.20.0
UNAME_S := $(shell uname -s)
LIB_EXT := so
RUNTIME_LIB := libonnxruntime.so
RPATH_LDFLAGS := -r $(LIB_DIR)
DIST_RPATH_LDFLAGS := -r \$$ORIGIN/lib
ifeq ($(UNAME_S),Darwin)
	LIB_EXT := dylib
	RUNTIME_LIB := libonnxruntime.dylib
	RPATH_LDFLAGS := -extldflags=-Wl,-rpath,$(LIB_DIR)
	DIST_RPATH_LDFLAGS := -extldflags=-Wl,-rpath,@executable_path/lib
endif

# Keep the local engine independent of user and CI overrides to BUILD_TAGS.
ASR_TAGS := tinyasr
LIB_GLOB := $(LIB_DIR)/libonnxruntime*.$(LIB_EXT)*
MODEL_FILES := silero_vad.onnx silero_vad_v4.onnx en-ru-uk.tzf tinylid.bin
export CGO_LDFLAGS := -L$(LIB_DIR) -lonnxruntime
export WITH_WHISPER
ifeq ($(WITH_WHISPER),1)
export CGO_CFLAGS := -I$(WHISPER_DIR)/include -I$(WHISPER_DIR)/ggml/include
export CGO_LDFLAGS += -lwhisper -lggml -lggml-base -lggml-cpu
LIB_GLOB += $(LIB_DIR)/libwhisper*.$(LIB_EXT)* $(LIB_DIR)/libggml*.$(LIB_EXT)*
MODEL_FILES += ggml-base.bin
else
ASR_TAGS += no_whisper
endif
export LD_LIBRARY_PATH := $(LIB_DIR):$(LD_LIBRARY_PATH)
export DYLD_LIBRARY_PATH := $(LIB_DIR):$(DYLD_LIBRARY_PATH)
export WHISPER_CPP_REF ONNX_VERSION

# Auto-detect nohook if X11 headers are missing on Linux
HAS_X11 := $(shell test -f /usr/include/X11/Xlib-xcb.h && echo 1 || echo 0)
BUILD_TAGS ?= $(if $(filter 0,$(HAS_X11)),nohook,)
# Accept space- or comma-separated BUILD_TAGS. Analysis tools expect commas.
empty :=
space := $(empty) $(empty)
comma := ,
GO_TAG_FLAGS = -tags "$(subst $(space),$(comma),$(strip $(ASR_TAGS) $(BUILD_TAGS)))"

all: build

help:
	@echo "Speak2Type Build System"
	@echo "  make deps     - Fetch models and build TinyASR (add WITH_WHISPER=1 to all targets for both engines)"
	@echo "  make build    - Compile binaries (fails if libs missing)"
	@echo "  make dist     - Create portable dist/ folder"
	@echo "  make dist-tray - Create dist/ with tray support"
	@echo "  make appimage - Build AppImage (requires appimagetool)"
	@echo "  make release  - Build AppImage + tarball"
	@echo "  make doctor   - Run strict diagnostics"
	@echo "  make test     - Run tests"
	@echo "  make vet      - Run go vet"
	@echo "  make ci-check - Run build, tests, and vet"
	@echo "  make clean    - Remove artifacts"

deps:
	@echo "⬇️  Downloading dependencies..."
	@command -v cargo >/dev/null || (echo "Install current stable Rust and Cargo to build TinyASR"; exit 1)
	./scripts/download_libs.sh
	./scripts/download_models.sh
	cargo build --offline --release --features c-api --manifest-path "$(TINYASR_DIR)/Cargo.toml" --target-dir "$(TINYASR_DIR)/target"
	cp "$(TINYASR_DIR)/target/release/libtinyasr.a" "$(LIB_DIR)/"
ifeq ($(WITH_WHISPER),1)
	./scripts/sync_whisper.sh
	./scripts/build_whisper.sh
endif

models:
	@echo "⬇️  Downloading model files..."
	./scripts/download_models.sh

check-env:
	@echo "🔍 Checking Build Environment..."
	@test -f $(LIB_DIR)/$(RUNTIME_LIB) || (echo "❌ $(RUNTIME_LIB) missing. Run 'make deps'"; exit 1)
	@test -f "$(LIB_DIR)/libtinyasr.a" && test -f "$(TINYASR_DIR)/include/tinyasr.h" && test -f "$(TINYASR_DIR)/include/tinylid.h" || (echo "TinyASR missing. Run 'make deps'"; exit 1)
ifeq ($(WITH_WHISPER),1)
	@test -f "$(WHISPER_DIR)/include/whisper.h" && test -f "$(LIB_DIR)/libwhisper.$(LIB_EXT)" || (echo "whisper.cpp missing. Run 'make WITH_WHISPER=1 deps'"; exit 1)
endif
	@for name in $(MODEL_FILES); do \
		test -s "$(MODELS_DIR)/$$name" || { echo "$$name missing. Run 'make WITH_WHISPER=$(WITH_WHISPER) models'"; exit 1; }; \
	done
	@echo "✅ Environment OK"

doctor:
	@./bin/speak2type doctor

build: check-env
	@echo "🔨 Building Speak2Type with tags: $(ASR_TAGS) $(BUILD_TAGS)..."
	@mkdir -p bin
	go build $(GO_TAG_FLAGS) -ldflags "-X $(VERSION_PKG)=$(VERSION) $(RPATH_LDFLAGS)" -o bin/speak2type ./cmd/speak2type
	@echo "✨ Build complete. Binary: ./bin/speak2type"

dist: check-env
	@echo "📦 Packaging for distribution..."
	@rm -rf dist && mkdir -p dist/lib dist/models
	# 1. Build with bundled-library rpath
	go build $(GO_TAG_FLAGS) -ldflags "-X $(VERSION_PKG)=$(VERSION) $(DIST_RPATH_LDFLAGS)" -o dist/speak2type ./cmd/speak2type
	# 2. Copy Libs
	cp $(LIB_GLOB) dist/lib/
	# 3. Copy Models
	cp $(addprefix $(MODELS_DIR)/,$(MODEL_FILES)) dist/models/
	# 4. Copy license and attribution
	cp LICENSE THIRD_PARTY_LICENSES.md dist/
	cp "$(TINYASR_DIR)/LICENSE" dist/LICENSE.tinyasr
	@echo "Speak2Type Portable" > dist/README.txt
	@echo "Run ./speak2type run" >> dist/README.txt
	@echo "✨ Distribution ready in ./dist"

dist-tray: override BUILD_TAGS += tray
dist-tray: dist

appimage: dist-tray
	@./scripts/build_appimage.sh

ifeq ($(UNAME_S),Darwin)
release: dist
	@./scripts/build_release.sh
else
release: dist-tray appimage
	@./scripts/build_release.sh
endif

# Exercise the real ASR worker with pinned public speech recordings in CI.
# Ordinary local unit tests stay offline after make deps.
.PHONY: test-speech speech-fixture compare-asr
speech-fixture:
	@mkdir -p testdata/tinyasr
	curl -fsSL --retry 3 "https://raw.githubusercontent.com/ggml-org/whisper.cpp/19ceec8eac980403b714d603e5ca31653cd42a3f/samples/jfk.wav" -o testdata/tinyasr/jfk.wav
	@echo "59dfb9a4acb36fe2a2affc14bacbee2920ff435cb13cc314a08c13f66ba7860e  testdata/tinyasr/jfk.wav" | shasum -a 256 -c -
	curl -fsSL --retry 3 "https://raw.githubusercontent.com/mozilla/DeepSpeech/6913ae817bc09159c64def7f130708682c197ba3/data/smoke_test/russian_sample_data/ru.wav" -o testdata/tinyasr/ru.wav
	@echo "9169f0202f4e34c5e9d0bdcc1105c99300519adcfc59c542393f1049c235b1f8  testdata/tinyasr/ru.wav" | shasum -a 256 -c -
	curl -fsSL --retry 3 "https://raw.githubusercontent.com/ShkarupyloMaksym/GMST/0a5ff5906797f2b12182376ea5f8695c3e2c6066/tests/fixtures/uk.wav" -o testdata/tinyasr/uk.wav
	@echo "aebebc62ca0dd8567a96b2d372f644d738b0c3e9245351cadb0bf5c04aa33f80  testdata/tinyasr/uk.wav" | shasum -a 256 -c -

test-speech: check-env speech-fixture
	SPEAK2TYPE_TEST_SPEECH=testdata/tinyasr go test $(GO_TAG_FLAGS) -count=1 -v -run '^TestTinyASRSpeech(Pipeline)?$$' ./internal/e2e

ifeq ($(WITH_WHISPER),1)
compare-asr: check-env speech-fixture
	SPEAK2TYPE_TEST_SPEECH=testdata/tinyasr go test $(GO_TAG_FLAGS) -count=1 -v -timeout 15m -run '^TestCompareASR(Metrics)?$$' ./internal/e2e
else
compare-asr:
	@echo "Build both engines with make WITH_WHISPER=1 deps compare-asr" >&2
	@exit 1
endif

ifeq ($(GITHUB_ACTIONS),true)
test: speech-fixture
test: export SPEAK2TYPE_TEST_SPEECH := testdata/tinyasr
endif

test: check-env
	@echo "🧪 Running tests..."
	go test $(GO_TAG_FLAGS) -v ./internal/... ./pkg/...

vet: check-env
	@echo "🔎 Running go vet..."
	go vet $(GO_TAG_FLAGS) ./...

staticcheck: check-env
	@echo "🔎 Running staticcheck..."
	staticcheck $(GO_TAG_FLAGS) ./...

govulncheck: check-env
	@echo "🔎 Running govulncheck..."
	govulncheck $(GO_TAG_FLAGS) ./...

ci-check: build test vet

clean:
	@echo "🧹 Cleaning up..."
	rm -rf bin/
