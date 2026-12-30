//go:build tray

package tray

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/asr"
	"github.com/Ostrovsky42/speak2type/internal/cli"
	"github.com/Ostrovsky42/speak2type/internal/daemon"
	"github.com/Ostrovsky42/speak2type/internal/event"
	"github.com/Ostrovsky42/speak2type/internal/ipc"
	"github.com/Ostrovsky42/speak2type/pkg/config"
	"github.com/getlantern/systray"
)

//go:embed assets/idle.png
var iconIdle []byte

//go:embed assets/recording.png
var iconRecording []byte

var (
	stateMu       sync.Mutex
	currentState  event.State = event.StateIdle
	currentHotkey             = ""
	stickyError               = false
	lastEventID   uint64
	doneTimer     *time.Timer
)

func RunTray() int {
	ensureTrayTempDir()
	if err := cli.AcquireTrayLock(); err != nil {
		fmt.Printf("⚠️  Tray already running or lock failed: %v\n", err)
		return 0
	}
	if err := cli.WriteTrayPID(); err != nil {
		fmt.Printf("⚠️  Failed to write tray PID: %v\n", err)
	}
	defer cli.RemoveTrayPID()

	systray.Run(onReady, onExit)
	return 0
}

func onReady() {
	systray.SetIcon(iconIdle)
	systray.SetTitle("Speak2Type")
	systray.SetTooltip("Speak2Type: Offline")

	mToggle := systray.AddMenuItem("Start/Stop Recording", "Start or stop recording")
	mConfig := systray.AddMenuItem("Open Config", "Open config file location")
	mReload := systray.AddMenuItem("Reload Config", "Reload configuration")
	systray.AddSeparator()

	mLang := systray.AddMenuItem("Language", "Select ASR language")
	mAuto := mLang.AddSubMenuItemCheckbox("Auto-detect", "", false)
	mEn := mLang.AddSubMenuItemCheckbox("English", "", false)
	mUk := mLang.AddSubMenuItemCheckbox("Ukrainian", "", false)
	mRu := mLang.AddSubMenuItemCheckbox("Russian", "", false)
	mOther := mLang.AddSubMenuItemCheckbox("Other...", "Custom language code", false)

	systray.AddSeparator()
	mProfile := systray.AddMenuItem("Profile", "Select behavior profile")
	mDic := mProfile.AddSubMenuItemCheckbox("Dictation", "Long pauses, stable", false)
	mCom := mProfile.AddSubMenuItemCheckbox("Commands", "Fast reaction", false)

	systray.AddSeparator()
	mASR := systray.AddMenuItem("ASR Provider", "Select speech recognition provider")
	mASRTiny := mASR.AddSubMenuItemCheckbox("Local TinyASR", "Use the offline TinyASR pack", false)
	mASRWhisper := mASR.AddSubMenuItemCheckbox("Local whisper.cpp", "Requires a WITH_WHISPER=1 build", false)
	if !asr.WhisperEnabled {
		mASRWhisper.Disable()
	}
	mASROpenAI := mASR.AddSubMenuItemCheckbox("OpenAI", "Use OpenAI audio transcriptions", false)
	mASRGroq := mASR.AddSubMenuItemCheckbox("Groq", "Use Groq speech-to-text", false)
	mASR.AddSubMenuItem("Switch providers while idle", "Check marks show the active daemon settings").Disable()
	mOpenAIKey := mASR.AddSubMenuItem("Set OpenAI API Key", "Store OpenAI API key in config")
	mGroqKey := mASR.AddSubMenuItem("Set Groq API Key", "Store Groq API key in config")

	systray.AddSeparator()
	mDoctor := systray.AddMenuItem("Run Doctor", "Check system status")
	mLogs := systray.AddMenuItem("Open Logs", "View daemon logs")
	systray.AddSeparator()
	mRestart := systray.AddMenuItem("Restart Speak2Type", "Restart daemon and tray")
	mStop := systray.AddMenuItem("Stop Speak2Type", "Stop daemon and tray")

	client := ipc.NewClient(daemon.GetSocketPath())
	providers := map[string]*systray.MenuItem{
		asr.ProviderTinyASR: mASRTiny,
		asr.ProviderWhisper: mASRWhisper,
		asr.ProviderOpenAI:  mASROpenAI,
		asr.ProviderGroq:    mASRGroq,
	}
	languages := map[string]*systray.MenuItem{"en": mEn, "uk": mUk, "ru": mRu, "auto": mAuto, "other": mOther}
	profiles := map[string]*systray.MenuItem{"dictation": mDic, "commands": mCom}
	var menuMu sync.Mutex
	applySettings := func(info ipc.StateInfo) {
		menuMu.Lock()
		defer menuMu.Unlock()
		checkSelection(providers, info.Provider)
		lang := info.Language
		if lang != "" && languages[lang] == nil {
			lang = "other"
		}
		checkSelection(languages, lang)
		checkSelection(profiles, info.Profile)
	}
	refreshSettings := func() error {
		info, err := client.CallState("status", nil)
		if err != nil {
			applySettings(ipc.StateInfo{})
			return err
		}
		applySettings(info)
		return nil
	}

	// Only this goroutine owns the event connection. Commands use separate sockets.
	go func() {
		for {
			if err := client.Connect(); err == nil {
				applySnapshot(client)
				if err := refreshSettings(); err != nil {
					showInfo(err.Error())
				}
				listenIPC(client, applySettings)
			}
			applySettings(ipc.StateInfo{})
			setOffline()
			time.Sleep(5 * time.Second)
		}
	}()

	callIPC := func(cmd string, params any) {
		if err := client.Call(cmd, params); err != nil {
			showInfo(err.Error())
		}
	}
	selectProvider := func(provider string) {
		info, err := client.CallState("set_provider", map[string]string{"provider": provider})
		if err != nil {
			// Runtime changes can succeed even when saving the preference fails.
			_ = refreshSettings()
			showInfo("Could not confirm provider selection. " + err.Error())
			return
		}
		applySettings(info)
		if info.Provider != provider {
			showInfo("The active provider is still " + info.Provider + ". Check the daemon's command-line options.")
		}
	}
	editKey := func(provider, title string) {
		if key := promptSecret(title); key != "" {
			if err := saveASRAPIKey(client, provider, key); err != nil {
				showInfo(err.Error())
				return
			}
			showInfo("API key saved.")
		}
	}

	// Command loop
	go func() {
		for {
			select {
			case <-mToggle.ClickedCh:
				callIPC("toggle", nil)
			case <-mConfig.ClickedCh:
				openConfigPath()
			case <-mReload.ClickedCh:
				callIPC("reload_config", nil)
			case <-mUk.ClickedCh:
				callIPC("set_lang", map[string]string{"lang": "uk"})
			case <-mEn.ClickedCh:
				callIPC("set_lang", map[string]string{"lang": "en"})
			case <-mRu.ClickedCh:
				callIPC("set_lang", map[string]string{"lang": "ru"})
			case <-mAuto.ClickedCh:
				callIPC("set_lang", map[string]string{"lang": "auto"})
			case <-mOther.ClickedCh:
				if lang := promptLanguage(); lang != "" {
					callIPC("set_lang", map[string]string{"lang": lang})
				} else {
					openConfigPath()
				}
			case <-mDic.ClickedCh:
				callIPC("set_profile", map[string]string{"profile": "dictation"})
			case <-mCom.ClickedCh:
				callIPC("set_profile", map[string]string{"profile": "commands"})
			case <-mASRTiny.ClickedCh:
				selectProvider(asr.ProviderTinyASR)
			case <-mASRWhisper.ClickedCh:
				selectProvider(asr.ProviderWhisper)
			case <-mASROpenAI.ClickedCh:
				selectProvider(asr.ProviderOpenAI)
			case <-mASRGroq.ClickedCh:
				selectProvider(asr.ProviderGroq)
			case <-mOpenAIKey.ClickedCh:
				editKey(asr.ProviderOpenAI, "OpenAI API Key")
			case <-mGroqKey.ClickedCh:
				editKey(asr.ProviderGroq, "Groq API Key")
			case <-mDoctor.ClickedCh:
				openTerminal("speak2type doctor")
			case <-mLogs.ClickedCh:
				openTerminal(fmt.Sprintf("tail -f %s", daemon.GetLogPath()))
			case <-mRestart.ClickedCh:
				execPath, _ := os.Executable()
				cmd := exec.Command(execPath, "restart")
				_ = cmd.Start()
			case <-mStop.ClickedCh:
				callIPC("quit", nil)
				time.AfterFunc(200*time.Millisecond, systray.Quit)
			}
		}
	}()
}

func checkSelection(items map[string]*systray.MenuItem, active string) {
	for name, item := range items {
		if name == active {
			item.Check()
		} else {
			item.Uncheck()
		}
	}
}

func listenIPC(client *ipc.Client, applySettings func(ipc.StateInfo)) {
	client.Listen(func(msg ipc.Message) {
		switch msg.Event {
		case "app_event":
			var evt event.Event
			if err := json.Unmarshal(msg.Data, &evt); err == nil {
				applyEvent(evt)
			}
		case "state":
			var info ipc.StateInfo
			if err := json.Unmarshal(msg.Data, &info); err == nil {
				applySettings(info)
			}
		}
	})
}

func applySnapshot(client *ipc.Client) {
	raw, err := client.CallRaw("get_state", nil)
	if err != nil {
		setOffline()
		return
	}
	var snap ipc.AppState
	if err := json.Unmarshal(raw, &snap); err != nil {
		return
	}

	stateMu.Lock()
	if snap.State != "" {
		currentState = event.State(snap.State)
	} else {
		currentState = event.StateIdle
	}
	currentHotkey = formatHotkey(snap.Hotkey)
	lastEventID = snap.LastEventID
	stickyError = currentState == event.StateError
	done := currentState == event.StateDone
	stateMu.Unlock()

	if done {
		scheduleDoneReset()
	}
	updateStatus()
}

func applyEvent(evt event.Event) {
	stateMu.Lock()
	if evt.ID != 0 && evt.ID <= lastEventID {
		stateMu.Unlock()
		return
	}
	if evt.ID != 0 {
		lastEventID = evt.ID
	}
	if evt.Hotkey != "" {
		currentHotkey = formatHotkey(evt.Hotkey)
	}

	switch evt.Type {
	case event.TypeAppStarted:
		stickyError = false
		if evt.State != "" {
			currentState = evt.State
		} else {
			currentState = event.StateIdle
		}
	case event.TypeRecordingStarted:
		stickyError = false
		currentState = event.StateRecording
	case event.TypeRecordingStopped, event.TypeTranscriptionStarted:
		if !stickyError {
			currentState = event.StateTranscribing
		}
	case event.TypeInjectionStarted, event.TypeInjectionFinished:
		if !stickyError && evt.State != "" {
			currentState = evt.State
		}
	case event.TypeDone:
		if !stickyError {
			currentState = event.StateDone
		}
	case event.TypeError:
		stickyError = true
		currentState = event.StateError
	default:
		if !stickyError && evt.State != "" {
			currentState = evt.State
		}
	}
	state := currentState
	stateMu.Unlock()

	if state == event.StateDone {
		scheduleDoneReset()
	}
	updateStatus()
}

func scheduleDoneReset() {
	stateMu.Lock()
	if doneTimer != nil {
		doneTimer.Stop()
	}
	doneTimer = time.AfterFunc(2*time.Second, func() {
		stateMu.Lock()
		if currentState == event.StateDone && !stickyError {
			currentState = event.StateIdle
		}
		stateMu.Unlock()
		updateStatus()
	})
	stateMu.Unlock()
}

func updateStatus() {
	stateMu.Lock()
	state := currentState
	hotkey := currentHotkey
	if stickyError {
		state = event.StateError
	}
	stateMu.Unlock()

	if state == "" {
		state = event.StateIdle
	}

	label := formatState(state)
	tooltip := fmt.Sprintf("Speak2Type: %s", label)
	if hotkey != "" {
		tooltip += fmt.Sprintf(" | Hotkey: %s", hotkey)
	}

	if state == event.StateRecording {
		systray.SetIcon(iconRecording)
	} else {
		systray.SetIcon(iconIdle)
	}
	systray.SetTooltip(tooltip)
}

func setOffline() {
	stateMu.Lock()
	stickyError = false
	currentState = event.StateIdle
	stateMu.Unlock()
	systray.SetIcon(iconIdle)
	systray.SetTooltip("Speak2Type: Offline")
}

func formatState(state event.State) string {
	switch state {
	case event.StateRecording:
		return "Recording"
	case event.StateTranscribing:
		return "Transcribing"
	case event.StateInjecting:
		return "Injecting"
	case event.StateDone:
		return "Done"
	case event.StateError:
		return "Error"
	default:
		return "Idle"
	}
}

func formatHotkey(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return strings.ToUpper(value)
}

func saveASRAPIKey(client *ipc.Client, provider, key string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	switch provider {
	case asr.ProviderOpenAI:
		cfg.ASR.OpenAIAPIKey = strings.TrimSpace(key)
	case asr.ProviderGroq:
		cfg.ASR.GroqAPIKey = strings.TrimSpace(key)
	default:
		return fmt.Errorf("unsupported API key provider %q", provider)
	}
	if err := cfg.Save(); err != nil {
		return err
	}
	info, err := client.CallState("status", nil)
	if err != nil {
		return fmt.Errorf("API key saved, but daemon status is unavailable: %w", err)
	}
	if info.Provider != provider {
		return nil
	}
	if err := client.Call("reload_config", map[string]bool{"keys_only": true}); err != nil {
		return fmt.Errorf("API key saved, but reload failed: %w", err)
	}
	return nil
}

func promptSecret(title string) string {
	if runtime.GOOS != "linux" {
		openConfigPath()
		return ""
	}
	if _, err := exec.LookPath("zenity"); err != nil {
		openConfigPath()
		return ""
	}
	out, err := exec.Command("zenity", "--password", "--title", title).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func showInfo(message string) {
	if runtime.GOOS == "linux" {
		cmd := exec.Command("zenity", "--info", "--no-markup", "--text", message)
		if err := cmd.Start(); err == nil {
			go cmd.Wait()
			return
		}
	}
	systray.SetTooltip("Speak2Type: " + message)
}

func openConfigPath() {
	path, err := config.ConfigPath()
	if err != nil {
		return
	}
	openPath(path)
}

func openPath(path string) {
	if runtime.GOOS == "linux" {
		exec.Command("xdg-open", path).Start()
	}
}

func onExit() {
}

func openTerminal(cmd string) {
	if runtime.GOOS == "linux" {
		exec.Command("x-terminal-emulator", "-e", "bash", "-c", cmd+"; read").Start()
	}
}

func promptLanguage() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if _, err := exec.LookPath("zenity"); err != nil {
		return ""
	}
	out, err := exec.Command("zenity", "--entry", "--text=Language code (e.g. ru, en, de, auto)").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func ensureTrayTempDir() {
	if os.Getenv("SNAP") == "" {
		return
	}

	tmp := os.Getenv("TMPDIR")
	if tmp != "" && !strings.HasPrefix(tmp, "/tmp") {
		return
	}

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir != "" && !strings.HasPrefix(runtimeDir, "/tmp") {
		dir := filepath.Join(runtimeDir, "speak2type")
		if err := os.MkdirAll(dir, 0700); err == nil {
			_ = os.Setenv("TMPDIR", dir)
			return
		}
	}

	cacheDir, err := os.UserCacheDir()
	if err != nil || cacheDir == "" {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			cacheDir = filepath.Join(home, ".cache")
		}
	}
	if cacheDir == "" {
		return
	}

	dir := filepath.Join(cacheDir, "speak2type", "tmp")
	if err := os.MkdirAll(dir, 0700); err == nil {
		_ = os.Setenv("TMPDIR", dir)
	}
}
