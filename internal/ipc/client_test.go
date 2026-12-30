package ipc

import (
	"encoding/json"
	"io"
	"net"
	"testing"
)

func TestCallStateWaitsForDaemonReply(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tt := range []struct {
		name, reply, wantProvider, wantError string
	}{
		{"active", `{"provider":"tinyasr","state":"idle"}`, "tinyasr", ""},
		{"rejected", `{"error":"recording in progress"}`, "", "recording in progress"},
		{"legacy", `{"result":"reloaded"}`, "", "daemon did not report its active ASR provider"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const path = "daemon.sock"
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()

			sent := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					sent <- err
					return
				}
				defer conn.Close()
				var req Message
				if err := json.NewDecoder(conn).Decode(&req); err != nil {
					sent <- err
					return
				}
				_, err = io.WriteString(conn, `{"event":"state","data":{"provider":"groq"}}
{"event":"app_event","data":{"state":"idle"}}
`+tt.reply+"\n")
				sent <- err
			}()

			state, err := NewClient(path).CallState("set_provider", map[string]string{"provider": "tinyasr"})
			if serverErr := <-sent; serverErr != nil {
				t.Fatal(serverErr)
			}
			if tt.wantError != "" {
				if err == nil || err.Error() != tt.wantError {
					t.Fatalf("error = %v, want %q", err, tt.wantError)
				}
			} else if err != nil || state.Provider != tt.wantProvider {
				t.Fatalf("provider = %q, err = %v, want %q", state.Provider, err, tt.wantProvider)
			}
		})
	}
}
