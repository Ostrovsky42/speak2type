package ipc

import (
	"encoding/json"
	"net"
	"testing"
	"time"
)

func TestBroadcastBurstPrecedesReply(t *testing.T) {
	t.Chdir(t.TempDir())
	s := NewServer("burst.sock")
	const count = 64
	s.HandleFunc = func(Message) (interface{}, error) {
		for i := range count {
			s.Broadcast("state", i)
		}
		return map[string]int{"reply": count}, nil
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()

	conn, err := net.Dial("unix", s.socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(conn).Encode(Message{Command: "burst"}); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	dec := json.NewDecoder(conn)
	for i := range count {
		var msg struct {
			Event string
			Data  int
		}
		if err := dec.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		if msg.Event != "state" || msg.Data != i {
			t.Fatalf("packet %d = %+v", i, msg)
		}
	}
	var response struct{ Reply int }
	if err := dec.Decode(&response); err != nil || response.Reply != count {
		t.Fatalf("response = %+v, err = %v", response, err)
	}
}

// Keep the writer parked in Write until Stop closes it, regardless of CPU speed.
type stalledConn struct {
	net.Conn
	writing chan struct{}
}

func (c *stalledConn) SetWriteDeadline(time.Time) error { return nil }

func (c *stalledConn) Write(p []byte) (int, error) {
	close(c.writing)
	return c.Conn.Write(p)
}

func TestBroadcastOverflowAndShutdown(t *testing.T) {
	s := NewServer("")
	server, peer := net.Pipe()
	defer peer.Close()
	stalled := &stalledConn{Conn: server, writing: make(chan struct{})}
	s.serveConn(stalled)
	var client *serverConn
	s.conns.Range(func(key, _ any) bool {
		client = key.(*serverConn)
		return false
	})

	go s.Broadcast("state", 0)
	select {
	case <-stalled.writing:
	case <-time.After(3 * time.Second):
		t.Fatal("writer never received the initial broadcast")
	}
	sent := make(chan struct{})
	go func() {
		for i := range outboundQueueSize + 1 {
			s.Broadcast("state", i+1)
		}
		close(sent)
	}()
	select {
	case <-sent:
	case <-time.After(3 * time.Second):
		t.Fatal("stalled subscriber blocked broadcast")
	}
	select {
	case <-client.done:
	default:
		t.Fatal("overflow did not signal disconnection")
	}

	stopped := make(chan struct{})
	go func() {
		s.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not unblock the reader and writer")
	}
	if _, ok := s.conns.Load(client); ok {
		t.Fatal("Stop returned before client cleanup")
	}
}
