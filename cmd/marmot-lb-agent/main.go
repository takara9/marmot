package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type agentState struct {
	LastAppliedHash string    `json:"lastAppliedHash"`
	LastAppliedAt   time.Time `json:"lastAppliedAt"`
	LastError       string    `json:"lastError,omitempty"`
}

func main() {
	intervalSeconds := flag.Int("interval-seconds", 5, "Reconcile interval in seconds")
	desiredConfig := flag.String("desired-config", "/etc/haproxy/haproxy-desired.cfg", "Path to desired HAProxy config")
	activeConfig := flag.String("active-config", "/etc/haproxy/haproxy.cfg", "Path to active HAProxy config")
	stateFile := flag.String("state-file", "/var/lib/marmot/lb-agent/state.json", "Path to agent state file")
	lockFile := flag.String("lock-file", "/var/lib/marmot/lb-agent/agent.lock", "Path to single-instance lock file")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))

	if *intervalSeconds <= 0 {
		slog.Error("interval-seconds must be positive")
		os.Exit(1)
	}

	lockHandle, err := acquireLock(*lockFile)
	if err != nil {
		slog.Error("failed to acquire lock", "err", err)
		os.Exit(1)
	}
	defer releaseLock(lockHandle)

	ticker := time.NewTicker(time.Duration(*intervalSeconds) * time.Second)
	defer ticker.Stop()

	for {
		reconcile(*desiredConfig, *activeConfig, *stateFile)
		<-ticker.C
	}
}

func acquireLock(path string) (*os.File, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("lock file path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func releaseLock(file *os.File) {
	if file == nil {
		return
	}
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	_ = file.Close()
}

func reconcile(desiredConfig, activeConfig, stateFile string) {
	desired, err := os.ReadFile(desiredConfig)
	if err != nil {
		if os.IsNotExist(err) {
			slog.Info("desired config not found yet", "path", desiredConfig)
			return
		}
		slog.Error("failed to read desired config", "err", err)
		return
	}

	hash := sha256.Sum256(desired)
	desiredHash := hex.EncodeToString(hash[:])

	state := loadState(stateFile)
	if strings.TrimSpace(state.LastAppliedHash) == desiredHash {
		return
	}

	tmpPath := activeConfig + ".candidate"
	if err := os.WriteFile(tmpPath, desired, 0o644); err != nil {
		state.LastError = fmt.Sprintf("failed to write candidate config: %v", err)
		saveState(stateFile, state)
		slog.Error("failed to write candidate config", "err", err)
		return
	}

	if output, err := exec.Command("haproxy", "-c", "-f", tmpPath).CombinedOutput(); err != nil {
		state.LastError = fmt.Sprintf("haproxy validation failed: %v: %s", err, strings.TrimSpace(string(output)))
		saveState(stateFile, state)
		slog.Error("haproxy validation failed", "err", state.LastError)
		_ = os.Remove(tmpPath)
		return
	}

	if err := os.Rename(tmpPath, activeConfig); err != nil {
		state.LastError = fmt.Sprintf("failed to activate config: %v", err)
		saveState(stateFile, state)
		slog.Error("failed to activate config", "err", state.LastError)
		return
	}

	if output, err := exec.Command("systemctl", "reload", "haproxy").CombinedOutput(); err != nil {
		state.LastError = fmt.Sprintf("haproxy reload failed: %v: %s", err, strings.TrimSpace(string(output)))
		saveState(stateFile, state)
		slog.Error("haproxy reload failed", "err", state.LastError)
		return
	}

	state.LastAppliedHash = desiredHash
	state.LastAppliedAt = time.Now()
	state.LastError = ""
	saveState(stateFile, state)
	slog.Info("applied desired haproxy config", "hash", desiredHash)
}

func loadState(path string) agentState {
	data, err := os.ReadFile(path)
	if err != nil {
		return agentState{}
	}
	var state agentState
	if err := json.Unmarshal(data, &state); err != nil {
		return agentState{}
	}
	return state
}

func saveState(path string, state agentState) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		slog.Error("failed to create state directory", "err", err)
		return
	}
	data, err := json.Marshal(state)
	if err != nil {
		slog.Error("failed to marshal state", "err", err)
		return
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		slog.Error("failed to write state", "err", err)
	}
}