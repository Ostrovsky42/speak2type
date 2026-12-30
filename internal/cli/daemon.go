package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Ostrovsky42/speak2type/internal/daemon"
	"github.com/Ostrovsky42/speak2type/internal/ipc"
)

// GetXDGPath returns a path in XDG_RUNTIME_DIR or Fallback
func GetXDGPath(subdir, filename string, isState bool) string {
	return daemon.GetXDGPath(subdir, filename, isState)
}

func getPIDPath() string    { return GetXDGPath("speak2type", "speak2type.pid", false) }
func getLockPath() string   { return GetXDGPath("speak2type", "speak2type.lock", false) }
func GetLogPath() string    { return GetXDGPath("speak2type", "speak2type.log", true) }
func GetSocketPath() string { return GetXDGPath("speak2type", "speak2type.sock", false) }

// RunStop finds the running daemon via PID file and kills it.
func RunStop() int {
	pidPath := getPIDPath()
	data, err := os.ReadFile(pidPath)
	if err != nil {
		fmt.Printf("❌ No active Speak2Type process found (checked %s)\n", pidPath)
		return 1
	}

	pidStr := strings.TrimSpace(string(data))
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		fmt.Printf("❌ Invalid PID in %s: %v\n", pidPath, err)
		return 1
	}

	if !isSpeak2TypeProcess(pid) {
		fmt.Printf("⚠️  PID %d exists but doesn't look like Speak2Type. Clearing stale PID file.\n", pid)
		os.Remove(pidPath)
		return 1
	}

	fmt.Printf("🛑 Stopping Speak2Type (PID %d)...\n", pid)

	process, err := os.FindProcess(pid)
	if err != nil {
		fmt.Printf("❌ Failed to find process %d: %v\n", pid, err)
		os.Remove(pidPath)
		return 1
	}

	// Send SIGTERM
	process.Signal(syscall.SIGTERM)

	// Wait a bit for it to cleanup
	timeWait := 2 * time.Second
	start := time.Now()
	for time.Since(start) < timeWait {
		if err := process.Signal(syscall.Signal(0)); err != nil {
			fmt.Println("✅ Speak2Type stopped.")
			os.Remove(pidPath)
			return 0
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Force kill if still there
	fmt.Println("⚠️  Process didn't stop, sending SIGKILL...")
	process.Signal(syscall.SIGKILL)
	os.Remove(pidPath)
	return 0
}

// RunStatus shows info about the daemon
func RunStatus() int {
	pidPath := getPIDPath()
	data, err := os.ReadFile(pidPath)
	if err != nil {
		fmt.Println("Status: NOT RUNNING")
		return 0
	}

	pidStr := strings.TrimSpace(string(data))
	pid, _ := strconv.Atoi(pidStr)

	process, err := os.FindProcess(pid)
	if err == nil && process.Signal(syscall.Signal(0)) == nil {
		fmt.Printf("Status: RUNNING (PID %d)\n", pid)
		fmt.Printf("Log file: %s\n", GetLogPath())
		// Peek at environment of the process? (Optional, might be complex)
		return 0
	}

	fmt.Printf("Status: STALE (PID %d found in file but process is dead)\n", pid)
	return 0
}

var lockFile *os.File

func AcquireLock() error {
	path := getLockPath()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}

	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		f.Close()
		return fmt.Errorf("speak2type is already running (locked at %s)", path)
	}
	lockFile = f // Keep it open
	return nil
}

func WritePID() error {
	pid := os.Getpid()
	return os.WriteFile(getPIDPath(), []byte(strconv.Itoa(pid)), 0644)
}

func RemovePID() {
	os.Remove(getPIDPath())
	if lockFile != nil {
		syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		lockFile.Close()
		os.Remove(getLockPath())
		lockFile = nil
	}
}
func getTrayPIDPath() string  { return GetXDGPath("speak2type", "speak2type_tray.pid", false) }
func getTrayLockPath() string { return GetXDGPath("speak2type", "speak2type_tray.lock", false) }

var trayLockFile *os.File

func AcquireTrayLock() error {
	path := getTrayLockPath()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}

	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		f.Close()
		return fmt.Errorf("speak2type tray is already running (locked at %s)", path)
	}
	trayLockFile = f // Keep it open
	return nil
}

func WriteTrayPID() error {
	pid := os.Getpid()
	return os.WriteFile(getTrayPIDPath(), []byte(strconv.Itoa(pid)), 0644)
}

func RemoveTrayPID() {
	os.Remove(getTrayPIDPath())
	if trayLockFile != nil {
		syscall.Flock(int(trayLockFile.Fd()), syscall.LOCK_UN)
		trayLockFile.Close()
		os.Remove(getTrayLockPath())
		trayLockFile = nil
	}
}

// RunStopTray finds the running tray process via PID file and kills it.
func RunStopTray() int {
	pidPath := getTrayPIDPath()
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return 0 // No active tray
	}

	pidStr := strings.TrimSpace(string(data))
	pid, err := strconv.Atoi(pidStr)
	if err != nil || !isSpeak2TypeProcess(pid) {
		os.Remove(pidPath)
		return 0
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		os.Remove(pidPath)
		return 0
	}

	// Send SIGTERM
	process.Signal(syscall.SIGTERM)

	// Wait up to 2 seconds for exit
	start := time.Now()
	for time.Since(start) < 2*time.Second {
		if err := process.Signal(syscall.Signal(0)); err != nil {
			os.Remove(pidPath)
			return 0
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Kill if still there
	process.Signal(syscall.SIGKILL)
	os.Remove(pidPath)
	return 0
}

// RunRestart terminates the running daemon and tray, and spawns a new instance.
func RunRestart() int {
	fmt.Println("🔄 Restarting Speak2Type...")

	// 1. Stop tray
	RunStopTray()

	// 2. Stop daemon
	RunStop()

	// Wait a moment for processes to clean up and locks to release
	time.Sleep(500 * time.Millisecond)

	// 3. Start them again
	execPath, err := os.Executable()
	if err != nil {
		fmt.Printf("❌ Failed to get executable path: %v\n", err)
		return 1
	}

	cmd := exec.Command(execPath, "run")
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		fmt.Printf("❌ Failed to restart Speak2Type: %v\n", err)
		return 1
	}

	fmt.Println("✅ Speak2Type restarted successfully.")
	return 0
}

// Match the executable name on both desktop platforms before using a saved PID.
func isSpeak2TypeProcess(pid int) bool {
	if pid <= 0 {
		return false
	}
	var path string
	if runtime.GOOS == "darwin" {
		name, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
		if err != nil {
			return false
		}
		path = strings.TrimSpace(string(name))
	} else {
		target, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
		if err != nil {
			return false
		}
		path = strings.TrimSuffix(target, " (deleted)")
	}
	exe, err := os.Executable()
	return err == nil && filepath.Base(path) == filepath.Base(exe)
}

func processRunning(pidPath string) bool {
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return err == nil && isSpeak2TypeProcess(pid)
}

func IsDaemonRunning() bool { return processRunning(getPIDPath()) }
func IsTrayRunning() bool   { return processRunning(getTrayPIDPath()) }

// StartDaemonIfNeeded checks if the daemon is running and, if not, starts it.
func StartDaemonIfNeeded() error {
	return StartDaemonIfNeededWithArgs(nil)
}

// StartDaemonIfNeededWithArgs starts the daemon with extra run flags when needed.
func StartDaemonIfNeededWithArgs(args []string) error {
	if IsDaemonRunning() {
		if len(args) != 0 {
			return fmt.Errorf("daemon already running: stop it before changing run flags")
		}
		return ipc.NewClient(GetSocketPath()).Call("ping", nil)
	}

	// Find the path to the current executable
	execPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}

	logPath := GetLogPath()

	daemonArgs := []string{"run", "--daemon"}
	for _, arg := range args {
		if arg == "--daemon" {
			continue
		}
		daemonArgs = append(daemonArgs, arg)
	}

	cmd := exec.Command(execPath, daemonArgs...)
	cmd.Env = os.Environ()
	cmd.Env = append(cmd.Env, "SPEAK2TYPE_DAEMON=1")

	// Create directories for log file if they don't exist
	logDir := filepath.Dir(logPath)
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log directory: %w", err)
	}

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err == nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
		defer logFile.Close()
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to spawn daemon: %w", err)
	}

	// A stale socket or a failed model load must never trigger a second
	// daemon launch with different (possibly cloud) settings.
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	client := ipc.NewClient(GetSocketPath())
	for range 100 {
		select {
		case err := <-exited:
			return fmt.Errorf("daemon exited before ready (%v), see %s", err, logPath)
		case <-time.After(100 * time.Millisecond):
			if client.Call("ping", nil) == nil {
				return nil
			}
		}
	}
	return fmt.Errorf("daemon did not become ready, see %s", logPath)
}
