package ipc

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Message defines the JSON structure for IPC
type Message struct {
	Command string          `json:"command,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Event   string          `json:"event,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// StateInfo defines the state sent to clients
type StateInfo struct {
	State           string `json:"state"`
	Recording       bool   `json:"recording"`
	Language        string `json:"language"`
	Provider        string `json:"provider"`
	Profile         string `json:"profile"`
	SessionID       uint64 `json:"session_id"`
	WindowCount     uint64 `json:"window_count"`
	FinishedWindows uint64 `json:"finished_windows"`
	FailedWindows   uint64 `json:"failed_windows"`
	PendingASR      int    `json:"pending_asr,omitempty"`
	PendingInput    int    `json:"pending_input,omitempty"`
	LastError       string `json:"last_error,omitempty"`
	FocusWindow     string `json:"focus_window,omitempty"`
}

type Server struct {
	socketPath string
	listener   net.Listener
	accept     sync.WaitGroup
	handlers   sync.WaitGroup
	conns      sync.Map // *serverConn -> struct{}

	HandleFunc func(msg Message) (interface{}, error)
}

func NewServer(socketPath string) *Server {
	return &Server{
		socketPath: socketPath,
	}
}

func (s *Server) Start() error {
	// Ensure directory exists
	os.MkdirAll(filepath.Dir(s.socketPath), 0700)

	// Remove stale socket
	os.Remove(s.socketPath)

	l, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return err
	}
	s.listener = l

	s.accept.Go(s.acceptLoop)
	return nil
}

func (s *Server) Stop() {
	if s.listener != nil {
		s.listener.Close()
	}
	os.Remove(s.socketPath)
	s.accept.Wait()
	s.conns.Range(func(key, value interface{}) bool {
		client := key.(*serverConn)
		client.stop()
		client.Close()
		return true
	})
	s.handlers.Wait()
}

func (s *Server) acceptLoop() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.serveConn(conn)
	}
}

const outboundQueueSize = 128

type serverConn struct {
	net.Conn
	out  chan []byte
	done chan struct{}
	once sync.Once
}

func (s *Server) serveConn(conn net.Conn) {
	c := &serverConn{
		Conn: conn,
		out:  make(chan []byte, outboundQueueSize),
		done: make(chan struct{}),
	}
	s.conns.Store(c, struct{}{})
	s.handlers.Go(func() {
		defer s.conns.Delete(c)
		defer c.Close() // Unblock the decoder on a failed write or overflow.
		defer c.stop()
		c.writeLoop()
	})
	s.handlers.Go(func() { s.handleConn(c) })
}

func (c *serverConn) stop() {
	c.once.Do(func() { close(c.done) })
}

// Never perform socket I/O on the broadcasting goroutine. A lagging subscriber
// must reconnect instead of silently receiving an incomplete sequence.
func (c *serverConn) enqueue(raw []byte) bool {
	select {
	case <-c.done:
		return false
	case c.out <- raw:
		return true
	default:
		c.stop()
		return false
	}
}

func (c *serverConn) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case raw := <-c.out:
			if raw == nil {
				return
			}
			if err := c.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				return
			}
			if n, err := c.Write(raw); err != nil || n != len(raw) {
				return
			}
		}
	}
}

func (s *Server) handleConn(c *serverConn) {
	defer c.enqueue(nil) // A half-closed command socket may still be awaiting its reply.
	dec := json.NewDecoder(c)
	for {
		var msg Message
		if err := dec.Decode(&msg); err != nil {
			return
		}

		if s.HandleFunc != nil {
			resp, err := s.HandleFunc(msg)
			if err != nil {
				resp = map[string]string{"error": err.Error()}
			}
			raw, err := json.Marshal(resp)
			if err != nil || !c.enqueue(append(raw, '\n')) {
				return
			}
		}
	}
}

// Broadcast sends an event to all connected clients.
func (s *Server) Broadcast(event string, data interface{}) {
	payload, err := json.Marshal(data)
	if err != nil {
		return
	}
	raw, err := json.Marshal(Message{Event: event, Data: payload})
	if err != nil {
		return
	}
	raw = append(raw, '\n')

	s.conns.Range(func(key, value interface{}) bool {
		key.(*serverConn).enqueue(raw)
		return true
	})
}
