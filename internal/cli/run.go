package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/audio"
	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/input"
	"github.com/Ostrovsky42/speak2type/internal/ipc"
	"github.com/Ostrovsky42/speak2type/internal/logging"
	"github.com/Ostrovsky42/speak2type/internal/merger"
	"github.com/Ostrovsky42/speak2type/internal/notify"
	"github.com/Ostrovsky42/speak2type/internal/session"
	"github.com/Ostrovsky42/speak2type/internal/vad"
	"github.com/Ostrovsky42/speak2type/internal/version"
	"github.com/Ostrovsky42/speak2type/pkg/config"
)

// RunSession executes the main session loop.
func RunSession(args []string) int {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	deviceIndex := fs.Int("device-index", -1, "capture device index")
	lang := fs.String("lang", "ru", "ASR language (bundled TinyASR: auto, en, ru, uk)")
	modelPath := fs.String("model", "models/silero_vad.onnx", "path to silero_vad.onnx")
	asrModelPath := fs.String("asr-model", "", "path to a local TinyASR .tzf or Whisper GGML model (overrides config asr.model_path)")
	asrProvider := fs.String("asr-provider", "", "ASR provider: tinyasr, whisper, local (legacy), openai, or groq (overrides config asr.provider)")
	asrCloudModel := fs.String("asr-cloud-model", "", "cloud ASR model ID (overrides config asr.model)")
	asrEndpoint := fs.String("asr-endpoint", "", "OpenAI-compatible transcription endpoint override")
	asrAPIKeyEnv := fs.String("asr-api-key-env", "", "environment variable containing cloud ASR API key")
	asrPrompt := fs.String("asr-prompt", "", "optional TinyASR context terms or cloud ASR prompt")
	asrResponseFormat := fs.String("asr-response-format", "", "cloud ASR response format: json or text")
	asrTimeout := fs.Duration("asr-timeout", 0, "ASR window timeout (e.g. 10s, overrides config asr.timeout_seconds)")
	singleLogit := fs.Bool("single-logit", false, "treat VAD output as logit")
	forceWayland := fs.Bool("force-wayland-inject", false, "allow text injection on Wayland (risky)")
	noRestore := fs.Bool("no-restore", false, "don't restore clipboard after paste")
	dryRun := fs.Bool("dry-run", false, "don't perform actual injection, only log")
	observe := fs.Duration("observe", 0, "observe and print active window changes for the given duration (e.g. 10s)")
	focusDelay := fs.Int("focus-delay-ms", 0, "delay before paste (ms)")
	pasteDelay := fs.Int("paste-delay-ms", 700, "delay after Ctrl+V (ms) (default 700)")
	settleDelay := fs.Int("settle-delay-ms", 150, "delay after clipboard write (ms) (default 150)")
	daemon := fs.Bool("daemon", false, "run in background")
	hotkey := fs.String("hotkey", "", "global hotkey (default from config, fallback f8)")
	noHotkey := fs.Bool("no-hotkey", false, "skip global keyboard hooks, control recording via Enter or IPC")
	logLevel := fs.String("log-level", "", "log level: debug, info, warn, error")
	disableFocusGuard := fs.Bool("disable-focus-guard", false, "disable focus guard (allow pasting even if active window changed)")

	var sigChan chan os.Signal
	fs.Parse(args)

	providerFlag := strings.ToLower(strings.TrimSpace(*asrProvider))
	if strings.TrimSpace(*asrModelPath) != "" && (providerFlag == "openai" || providerFlag == "groq") {
		fmt.Println("Use --asr-cloud-model with a cloud provider. --asr-model selects a local model.")
		return 1
	}
	if IsDaemonRunning() {
		fmt.Println("❌ speak2type is already running.")
		return 1
	}

	if *daemon && os.Getenv("SPEAK2TYPE_DAEMON") != "1" {
		if err := StartDaemonIfNeededWithArgs(args); err != nil {
			fmt.Printf("❌ Failed to start daemon: %v\n", err)
			return 1
		}
		fmt.Printf("✅ Daemon ready. Logs: %s\n", GetLogPath())
		return 0
	}

	// Acquire lock before writing PID
	if err := AcquireLock(); err != nil {
		log.Fatalf("❌ Lock failed: %v", err)
	}

	if err := WritePID(); err != nil {
		log.Printf("⚠️  Failed to write PID file: %v", err)
	}
	defer RemovePID()

	shutdownChan := make(chan struct{})
	var shutdownOnce sync.Once
	requestShutdown := func() {
		shutdownOnce.Do(func() {
			close(shutdownChan)
		})
	}

	// Setup signal handling for clean exit
	sigChan = make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		s := <-sigChan
		log.Printf("Received signal %v, shutting down...", s)
		requestShutdown()
	}()

	cfg, cfgErr := config.Load()
	if cfgErr != nil {
		log.Printf("config load failed: %v (using defaults)", cfgErr)
		cfg = config.Default()
	}

	gateConfig, err := startupGateConfig(cfg.VAD)
	if err != nil {
		fmt.Printf("Invalid VAD configuration: %v\n", err)
		return 1
	}

	var cfgValue atomic.Value
	cfgValue.Store(cfg)

	bus := event.NewBus()
	logLevelOverride := strings.TrimSpace(*logLevel)
	startLogSubscriber(bus, func() logging.Level {
		if logLevelOverride != "" {
			return logging.Parse(logLevelOverride)
		}
		cfg, ok := cfgValue.Load().(*config.Config)
		if ok && cfg != nil {
			return logging.Parse(cfg.Logging.Level)
		}
		return logging.LevelInfo
	})
	startDropMonitor(bus)

	bus.Publish(event.Event{
		Type:    event.TypeAppStarted,
		Level:   event.LevelInfo,
		State:   event.StateIdle,
		Message: fmt.Sprintf("version=%s", version.Version),
	})
	if cfgErr != nil {
		bus.Publish(event.Event{
			Type:      event.TypeError,
			Level:     event.LevelWarn,
			State:     event.StateError,
			ErrorCode: "config_load_failed",
			Message:   cfgErr.Error(),
			Hint:      "fix the config file or remove it to use defaults",
		})
	}

	notifier, err := notify.New("Speak2Type")
	if err != nil {
		log.Printf("notifications disabled: %v", err)
	} else {
		defer notifier.Close()
		startNotifySubscriber(bus, notifier, &cfgValue)
	}

	hotkeyValue := strings.TrimSpace(*hotkey)
	langOverride := flagPresent(args, "lang")
	hotkeyOverride := *noHotkey || hotkeyValue != ""
	if hotkeyValue == "" {
		if cfg.Session.Hotkey != "" {
			hotkeyValue = cfg.Session.Hotkey
		} else {
			hotkeyValue = "f8"
		}
	}

	fmt.Println("🎹 Speak2Type Session Orchestrator")
	fmt.Println("===============================")

	// 1. Init Audio
	fmt.Println("Initializing Audio...")
	audioConfig := audio.DefaultConfig()
	devices, _ := audio.ListDevices(context.Background())
	if *deviceIndex >= 0 && *deviceIndex < len(devices) {
		audioConfig.DeviceID = &devices[*deviceIndex].ID
		fmt.Printf("  Using device: %s\n", devices[*deviceIndex].String())
	}

	audioSvc, err := audio.NewAudioService(audioConfig)
	if err != nil {
		fmt.Printf("❌ Audio Error: %v\n", err)
		bus.Publish(event.Event{
			Type:      event.TypeError,
			Level:     event.LevelError,
			State:     event.StateError,
			ErrorCode: "audio_init_failed",
			Message:   err.Error(),
			Hint:      "check audio device access and permissions",
		})
		return 1
	}
	defer audioSvc.Close()

	// 2. Init VAD
	fmt.Println("Initializing VAD...")
	vadConfig := vad.DefaultConfig()
	vadConfig.ModelPath = *modelPath
	vadConfig.SingleLogit = *singleLogit
	vadSvc, err := vad.NewVADService(vadConfig)
	if err != nil {
		fmt.Printf("❌ VAD Error: %v\n", err)
		bus.Publish(event.Event{
			Type:      event.TypeError,
			Level:     event.LevelError,
			State:     event.StateError,
			ErrorCode: "vad_init_failed",
			Message:   err.Error(),
			Hint:      "check VAD model path and dependencies",
		})
		return 1
	}
	defer vadSvc.Close()

	gate := vad.NewGate(gateConfig)

	buildASRConfig := func(source *config.Config) asr.ASRConfig {
		base := asr.DefaultConfig()
		base.Provider, base.ModelPath = source.ASR.ResolveASR(*asrProvider, *asrModelPath)
		base.VADPath = vadConfig.ModelPath
		base.Model = strings.TrimSpace(source.ASR.Model)
		if strings.TrimSpace(*asrCloudModel) != "" {
			base.Model = strings.TrimSpace(*asrCloudModel)
		}
		base.Endpoint = strings.TrimSpace(source.ASR.Endpoint)
		if strings.TrimSpace(*asrEndpoint) != "" {
			base.Endpoint = strings.TrimSpace(*asrEndpoint)
		}
		base.APIKey = strings.TrimSpace(source.ASR.APIKey)
		base.OpenAIAPIKey = strings.TrimSpace(source.ASR.OpenAIAPIKey)
		base.GroqAPIKey = strings.TrimSpace(source.ASR.GroqAPIKey)
		base.APIKeyEnv = strings.TrimSpace(source.ASR.APIKeyEnv)
		if strings.TrimSpace(*asrAPIKeyEnv) != "" {
			base.APIKeyEnv = strings.TrimSpace(*asrAPIKeyEnv)
		}
		base.Prompt = strings.TrimSpace(source.ASR.Prompt)
		if strings.TrimSpace(*asrPrompt) != "" {
			base.Prompt = strings.TrimSpace(*asrPrompt)
		}
		base.ResponseFormat = strings.TrimSpace(source.ASR.ResponseFormat)
		if base.ResponseFormat == "" {
			base.ResponseFormat = asr.DefaultConfig().ResponseFormat
		}
		if strings.TrimSpace(*asrResponseFormat) != "" {
			base.ResponseFormat = strings.TrimSpace(*asrResponseFormat)
		}
		if source.ASR.TimeoutSeconds > 0 {
			base.Timeout = time.Duration(source.ASR.TimeoutSeconds) * time.Second
		}
		if *asrTimeout > 0 {
			base.Timeout = *asrTimeout
		}
		base.SampleRate = int(audioConfig.SampleRate)

		effectiveLang := strings.TrimSpace(*lang)
		if !langOverride && source.ASR.LanguageMode != "" {
			effectiveLang = source.ASR.LanguageMode
		}
		if effectiveLang == "" {
			effectiveLang = "auto"
		}
		base.LanguageMode = effectiveLang
		return base
	}

	// 3. Init ASR
	asrConfig := buildASRConfig(cfg)
	fmt.Printf("Initializing ASR (%s)...\n", asrConfig.Provider)
	asrSvc, err := asr.NewASRService(asrConfig)
	if err != nil {
		fmt.Printf("❌ ASR Error: %v\n", err)
		bus.Publish(event.Event{
			Type:      event.TypeError,
			Level:     event.LevelError,
			State:     event.StateError,
			ErrorCode: "asr_init_failed",
			Message:   err.Error(),
			Hint:      "check ASR provider settings, model path, API key, and CPU/network availability",
		})
		return 1
	}
	defer asrSvc.Stop()
	asrSvc.Start()

	// 4. Init Merger
	fmt.Println("Initializing Merger...")
	mergerSvc := merger.NewMergerService(merger.DefaultConfig())

	// 5. Init Input Service
	fmt.Println("Initializing Input Injector...")
	inputConfig := input.Config{
		DisableFocusGuard: *disableFocusGuard || cfg.Session.DisableFocusGuard,

		Enabled:      true,
		ForceWayland: *forceWayland,
		DryRun:       *dryRun,
		FocusDelay:   time.Duration(*focusDelay) * time.Millisecond,
		SettleDelay:  time.Duration(*settleDelay) * time.Millisecond,
		PasteDelay:   time.Duration(*pasteDelay) * time.Millisecond,
	}
	inputSvc, err := input.NewKeyboardInjector(inputConfig)
	if err != nil {
		fmt.Printf("  ⚠️  Input Injector Warning: %v (continuing with text-only mode)\n", err)
		bus.Publish(event.Event{
			Type:      event.TypeError,
			Level:     event.LevelWarn,
			State:     event.StateError,
			ErrorCode: "injector_init_failed",
			Message:   err.Error(),
			Hint:      "ensure X11/Wayland permissions and accessibility settings",
		})
	}

	// 6. Observe Mode
	if *observe > 0 {
		if inputSvc == nil {
			fmt.Println("⚠️  Observe Mode disabled: input injector unavailable")
		} else {
			fmt.Printf("🔭 Observe Mode Active for %v (monitoring active windows)...\n", *observe)
			go func() {
				start := time.Now()
				lastWindow := ""
				for time.Since(start) < *observe {
					current := inputSvc.GetActiveWindow()
					if current != lastWindow {
						fmt.Printf(" [Observe] Active Window: %s\n", current)
						lastWindow = current
					}
					time.Sleep(500 * time.Millisecond)
				}
				fmt.Println("🔭 Observe Mode Finished.")
			}()
		}
	}

	// 7. Init Orchestrator
	fmt.Println("Initializing Orchestrator...")
	deps := session.Dependencies{
		Audio:  audioSvc,
		VAD:    vadSvc,
		Gate:   gate,
		ASR:    asrSvc,
		Merger: mergerSvc,
	}
	if inputSvc != nil {
		deps.Input = inputSvc
	}

	orchConfig := session.Config{
		SampleRate:        16000,
		ChunkSize:         vadConfig.ChunkSize,
		NoRestore:         *noRestore,
		DisableFocusGuard: *disableFocusGuard || cfg.Session.DisableFocusGuard,
	}

	orch := session.NewOrchestrator(orchConfig, deps)
	orch.SetEventBus(bus)
	orch.Start()
	defer orch.Stop()

	// Serialize settings updates across independent IPC connections.
	var settingsMu sync.Mutex
	changeSettings := func(msg ipc.Message) (interface{}, error) {
		settingsMu.Lock()
		defer settingsMu.Unlock()
		var params struct {
			Provider string `json:"provider"`
			Lang     string `json:"lang"`
			KeysOnly bool   `json:"keys_only"`
		}
		if len(msg.Params) > 0 {
			if err := json.Unmarshal(msg.Params, &params); err != nil {
				return nil, err
			}
		}
		saved, err := config.Load()
		if err != nil {
			return nil, err
		}
		next := buildASRConfig(saved)
		switch msg.Command {
		case "set_provider":
			switch params.Provider {
			case asr.ProviderTinyASR, asr.ProviderWhisper, asr.ProviderOpenAI, asr.ProviderGroq:
			default:
				return nil, fmt.Errorf("unknown provider %q", params.Provider)
			}
			if strings.TrimSpace(*asrProvider) != "" || strings.TrimSpace(*asrModelPath) != "" {
				return nil, fmt.Errorf("ASR provider is fixed by the command line, restart without --asr-provider or --asr-model to switch")
			}
			saved.ASR.SelectProvider(params.Provider)
			next = buildASRConfig(saved)
		case "set_lang":
			lang := strings.TrimSpace(params.Lang)
			if lang == "" {
				return nil, fmt.Errorf("lang is required")
			}
			next = asrSvc.Config()
			next.LanguageMode = lang
			saved.ASR.LanguageMode = lang
		case "reload_config":
			if !params.KeysOnly && saved.VAD != cfg.VAD {
				if _, err := startupGateConfig(saved.VAD); err != nil {
					return nil, err
				}
				log.Print("VAD settings changed, restart required to apply")
			}
			if params.KeysOnly {
				next = asrSvc.Config()
				next.OpenAIAPIKey = saved.ASR.OpenAIAPIKey
				next.GroqAPIKey = saved.ASR.GroqAPIKey
			}
		}
		if err := orch.ConfigureASR(next); err != nil {
			return nil, err
		}
		if msg.Command != "reload_config" {
			if err := saved.Save(); err != nil {
				return nil, fmt.Errorf("active provider is %s but preferences could not be saved: %w", next.Provider, err)
			}
		}
		cfgValue.Store(saved)
		if !hotkeyOverride && saved.Session.Hotkey != "" && saved.Session.Hotkey != hotkeyValue {
			log.Printf("config hotkey changed to %q; restart required to apply", saved.Session.Hotkey)
		}
		return orch.GetIPCState(), nil
	}

	// 5. IPC Server
	ipcPath := GetSocketPath()
	ipcServer := ipc.NewServer(ipcPath)
	ipcServer.HandleFunc = func(msg ipc.Message) (interface{}, error) {
		switch msg.Command {
		case "status":
			return orch.GetIPCState(), nil
		case "capture_stats":
			return audioSvc.CaptureStats(), nil
		case "get_state":
			snap := bus.Snapshot()
			return ipc.AppState{
				State:       string(snap.State),
				Hotkey:      snap.Hotkey,
				LastEventID: snap.LastEventID,
			}, nil
		case "toggle":
			err := orch.Toggle()
			if err != nil && !errors.Is(err, session.ErrProcessing) {
				bus.Publish(event.Event{
					Type:      event.TypeError,
					Level:     event.LevelError,
					State:     event.StateError,
					ErrorCode: "toggle_failed",
					Message:   err.Error(),
					Hint:      "wait for the current session to finish",
				})
			}
			return orch.GetIPCState(), err
		case "set_provider", "set_lang", "reload_config":
			return changeSettings(msg)
		case "set_profile":
			if err := setSessionProfile(msg.Params, orch.SetProfile); err != nil {
				return nil, err
			}
			return orch.GetIPCState(), nil
		case "quit":
			requestShutdown()
			return map[string]string{"result": "shutting_down"}, nil
		case "ping":
			return map[string]string{"result": "pong"}, nil
		default:
			return nil, fmt.Errorf("unknown command: %s", msg.Command)
		}
	}
	if err := ipcServer.Start(); err != nil {
		fmt.Printf("⚠️  IPC Server failed to start: %v\n", err)
	} else {
		fmt.Printf("📡 IPC Server listening at: %s\n", ipcPath)
		orch.SetIPC(ipcServer)
		ipcCh, cancelIPC := bus.Subscribe("ipc", 200)
		go func() {
			for evt := range ipcCh {
				ipcServer.Broadcast("app_event", evt)
			}
		}()
		defer cancelIPC()
		defer ipcServer.Stop()
	}

	// 7. UI Loop
	fmt.Println("\n✅ System Ready.")
	fmt.Println("Commands:")
	fmt.Println("  [Enter]    Toggle Recording (Continuous Mode)")
	fmt.Println("  exit/quit  Exit")
	fmt.Println("---------------------------------------------------")

	isDaemon := os.Getenv("SPEAK2TYPE_DAEMON") == "1"

	var progressMu sync.Mutex
	var progressStop chan struct{}
	stopProcessingProgress := func() {
		progressMu.Lock()
		stop := progressStop
		progressStop = nil
		progressMu.Unlock()
		if stop != nil {
			close(stop)
			if !isDaemon {
				fmt.Print("\r\033[K")
			}
		}
	}
	startProcessingProgress := func() {
		progressMu.Lock()
		if progressStop != nil {
			progressMu.Unlock()
			return
		}
		stop := make(chan struct{})
		progressStop = stop
		progressMu.Unlock()

		go func(start time.Time) {
			frames := []string{"⏳", "⌛"}
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			ticks := 0
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					ticks++
					elapsed := time.Since(start).Truncate(time.Second)
					state := orch.GetIPCState()
					if isDaemon {
						if ticks%10 == 0 {
							fmt.Printf("⏳ Processing... elapsed=%s %s\n", elapsed, formatProgress(state))
						}
					} else {
						fmt.Printf("\r\033[K%s Processing... %s %s", frames[ticks%len(frames)], elapsed, formatProgress(state))
					}
				}
			}
		}(time.Now())
	}

	// Event Printer
	go func() {
		defer stopProcessingProgress()
		for evt := range orch.Events() {
			switch evt.Type {
			case session.EventStateChange:
				if evt.State == session.StateProcessing {
					startProcessingProgress()
				} else {
					stopProcessingProgress()
				}
				fmt.Printf("\n🔄 State -> %s\n", evt.State)
			case session.EventFullText:
				if isDaemon {
					fmt.Printf("\nTranscription update (%d bytes)\n", len(evt.Text))
				} else {
					fmt.Printf("\r\033[K📝 %s\n", evt.Text)
				}
			case session.EventError:
				if !isDaemon && evt.Text != "" {
					fmt.Printf("\n⚠️  Injection Blocked: %v (text: %q)\n", evt.Error, evt.Text)
				} else {
					fmt.Printf("\n❌ Error: %v\n", evt.Error)
				}
			}
		}
	}()

	// 8. Hotkey Listener (F8)
	toggleFunc := func() {
		err := orch.Toggle()
		switch {
		case errors.Is(err, session.ErrProcessing):
			fmt.Printf("\n⏳  [Hotkey] Still processing... %s\n", formatProgress(orch.GetIPCState()))
		case err != nil:
			fmt.Printf("Failed: %v\n", err)
			bus.Publish(event.Event{
				Type:      event.TypeError,
				Level:     event.LevelError,
				State:     event.StateError,
				ErrorCode: "session_start_failed",
				Message:   err.Error(),
				Hint:      "check microphone access and retry",
			})
		}
	}

	if !*noHotkey {
		hl := NewHotkeyListener(hotkeyValue, toggleFunc)
		if err := hl.Start(); err != nil {
			fmt.Printf("⚠️  Hotkey disabled: %v\n", err)
			bus.Publish(event.Event{
				Type:      event.TypeError,
				Level:     event.LevelError,
				State:     event.StateError,
				ErrorCode: "hotkey_disabled",
				Message:   err.Error(),
				Hint:      "use Enter in the terminal or fix hotkey configuration",
			})
		} else {
			bus.Publish(event.Event{
				Type:   event.TypeHotkeyRegistered,
				Level:  event.LevelInfo,
				State:  event.StateIdle,
				Hotkey: formatHotkey(hotkeyValue),
			})
		}
		defer hl.Stop()
	}

	if os.Getenv("SPEAK2TYPE_DAEMON") == "1" {
		<-shutdownChan
		return 0
	}

	lineCh := make(chan string)
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			lineCh <- scanner.Text()
		}
		close(lineCh)
	}()

	for {
		select {
		case <-shutdownChan:
			log.Printf("Shutdown requested, exiting...")
			return 0
		case line, ok := <-lineCh:
			if !ok {
				return 0
			}
			if line == "exit" || line == "quit" {
				return 0
			}
			// Toggle logic (Enter key)
			toggleFunc()
		}
	}
}

func startupGateConfig(cfg config.VADConfig) (vad.GateConfig, error) {
	if !cfg.Enabled {
		return vad.GateConfig{}, fmt.Errorf("vad.enabled=false is unsupported, Speak2Type requires Silero VAD")
	}
	if !(cfg.Threshold > 0 && cfg.Threshold <= 1) {
		return vad.GateConfig{}, fmt.Errorf("vad.threshold must be greater than 0 and at most 1")
	}
	if cfg.MinSpeechDurationMS < 0 || cfg.MinSpeechDurationMS > 7000 {
		return vad.GateConfig{}, fmt.Errorf("vad.min_speech_duration_ms must be between 0 and 7000")
	}
	if cfg.MinSilenceDurationMS < 0 || cfg.MinSilenceDurationMS > 7000 {
		return vad.GateConfig{}, fmt.Errorf("vad.min_silence_duration_ms must be between 0 and 7000")
	}
	// Keep the usual 0.15 hysteresis gap, narrowing it for low thresholds.
	return vad.GateConfig{
		ThresholdStart:     cfg.Threshold,
		ThresholdEnd:       max(cfg.Threshold-0.15, cfg.Threshold/2),
		MinSpeechDuration:  time.Duration(cfg.MinSpeechDurationMS) * time.Millisecond,
		MinSilenceDuration: time.Duration(cfg.MinSilenceDurationMS) * time.Millisecond,
	}, nil
}

func setSessionProfile(raw json.RawMessage, set func(session.ProfileType) error) error {
	var params struct {
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return fmt.Errorf("invalid set_profile parameters: %w", err)
	}
	profile := strings.TrimSpace(params.Profile)
	if profile == "" {
		return fmt.Errorf("profile is required")
	}
	return set(session.ProfileType(profile))
}

func formatProgress(state ipc.StateInfo) string {
	return fmt.Sprintf("session_id=%d windows=%d/%d pending_asr=%d pending_input=%d",
		state.SessionID, state.FinishedWindows, state.WindowCount, state.PendingASR, state.PendingInput)
}

func startLogSubscriber(bus *event.Bus, levelFn func() logging.Level) {
	ch, _ := bus.Subscribe("log", 200)
	go func() {
		for evt := range ch {
			threshold := levelFn()
			msgLevel := logging.FromEventLevel(evt.Level)
			if !logging.Allowed(threshold, msgLevel) {
				continue
			}
			log.Println(formatEvent(evt))
		}
	}()
}

func startDropMonitor(bus *event.Bus) {
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			for _, drop := range bus.DrainDrops() {
				bus.Publish(event.Event{
					Type:    event.TypeSubscriberDropped,
					Level:   event.LevelWarn,
					Message: fmt.Sprintf("subscriber=%s drops=%d", drop.Name, drop.Count),
				})
			}
		}
	}()
}

func startNotifySubscriber(bus *event.Bus, notifier *notify.Notifier, cfgValue *atomic.Value) {
	ch, _ := bus.Subscribe("notify", 50)
	go func() {
		for evt := range ch {
			cfg, ok := cfgValue.Load().(*config.Config)
			if !ok || cfg == nil {
				continue
			}
			summary, body, urgency, timeout, ok := buildNotification(evt, cfg.Notifications)
			if !ok {
				continue
			}
			if err := notifier.Notify(summary, body, urgency, timeout); err != nil {
				log.Printf("notification failed: %v", err)
			}
		}
	}()
}

func buildNotification(evt event.Event, cfg config.NotificationConfig) (string, string, uint8, time.Duration, bool) {
	switch evt.Type {
	case event.TypeError:
		if !cfg.Errors {
			return "", "", 0, 0, false
		}
		body := evt.Message
		if evt.Hint != "" {
			if body != "" {
				body += "\n"
			}
			body += evt.Hint
		}
		if body == "" {
			body = "Unknown error"
		}
		return "Speak2Type Error", body, 2, 5 * time.Second, true
	case event.TypeDone:
		if !cfg.Done {
			return "", "", 0, 0, false
		}
		return "Speak2Type", "Done", 1, 2 * time.Second, true
	case event.TypeRecordingStarted:
		if !cfg.Recording {
			return "", "", 0, 0, false
		}
		return "Speak2Type", "Recording started", 1, 2 * time.Second, true
	case event.TypeRecordingStopped:
		if !cfg.Recording {
			return "", "", 0, 0, false
		}
		return "Speak2Type", "Recording stopped", 1, 2 * time.Second, true
	default:
		return "", "", 0, 0, false
	}
}

func formatHotkey(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return strings.ToUpper(value)
}

func formatEvent(evt event.Event) string {
	level := evt.Level
	if level == "" {
		level = event.LevelInfo
	}
	fields := []string{
		"time=" + evt.Time.Format(time.RFC3339Nano),
		"level=" + string(level),
		"event=" + string(evt.Type),
		"state=" + string(evt.State),
		fmt.Sprintf("id=%d", evt.ID),
	}
	if evt.SessionID != 0 {
		fields = append(fields, fmt.Sprintf("session_id=%d", evt.SessionID))
	}
	if evt.WindowID != 0 {
		fields = append(fields, fmt.Sprintf("window_id=%d", evt.WindowID))
	}
	if evt.Outcome != "" {
		fields = append(fields, "outcome="+evt.Outcome)
	}
	if evt.Hotkey != "" {
		fields = append(fields, fmt.Sprintf("hotkey=%q", evt.Hotkey))
	}
	if evt.TextLen > 0 {
		fields = append(fields, fmt.Sprintf("text_len=%d", evt.TextLen))
	}
	if evt.ErrorCode != "" {
		fields = append(fields, fmt.Sprintf("code=%s", evt.ErrorCode))
	}
	if evt.Message != "" {
		fields = append(fields, fmt.Sprintf("msg=%q", evt.Message))
	}
	if evt.Hint != "" {
		fields = append(fields, fmt.Sprintf("hint=%q", evt.Hint))
	}
	return strings.Join(fields, " ")
}

func flagPresent(args []string, name string) bool {
	short := "-" + name
	long := "--" + name
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == short || arg == long {
			return true
		}
		if strings.HasPrefix(arg, short+"=") || strings.HasPrefix(arg, long+"=") {
			return true
		}
	}
	return false
}
