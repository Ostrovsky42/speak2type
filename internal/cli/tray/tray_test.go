//go:build tray

package tray

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Ostrovsky42/speak2type/internal/ipc"
	"github.com/Ostrovsky42/speak2type/pkg/config"
)

func TestSaveASRAPIKeyPreservesProvider(t *testing.T) {
	for _, active := range []string{"tinyasr", "openai"} {
		t.Run(active, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			t.Setenv("HOME", dir)
			t.Setenv("XDG_CONFIG_HOME", dir)
			cfg := config.Default()
			cfg.ASR.Provider = active
			cfg.ASR.APIKeyEnv = "CUSTOM_ENV"
			if err := cfg.Save(); err != nil {
				t.Fatal(err)
			}
			const path = "daemon.sock"
			server := ipc.NewServer(path)
			reloaded := make(chan bool, 1)
			server.HandleFunc = func(msg ipc.Message) (any, error) {
				switch msg.Command {
				case "status":
				case "reload_config":
					var p struct {
						KeysOnly bool `json:"keys_only"`
					}
					if err := json.Unmarshal(msg.Params, &p); err != nil {
						return nil, err
					}
					reloaded <- p.KeysOnly
				default:
					return nil, errors.New("unexpected command: " + msg.Command)
				}
				return ipc.StateInfo{Provider: active}, nil
			}
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			defer server.Stop()
			if err := saveASRAPIKey(ipc.NewClient(path), "openai", " test-key "); err != nil {
				t.Fatal(err)
			}
			got, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			cfg.ASR.OpenAIAPIKey = "test-key"
			if got.ASR != cfg.ASR {
				t.Fatal("saving a key changed other ASR settings")
			}
			select {
			case keysOnly := <-reloaded:
				if !keysOnly || active != "openai" {
					t.Fatal("only the active provider should reload keys")
				}
			default:
				if active == "openai" {
					t.Fatal("missing active key reload")
				}
			}
		})
	}
}
