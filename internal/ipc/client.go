package ipc

import (
	"encoding/json"
	"errors"
	"net"
	"time"
)

const callTimeout = 10 * time.Second

type Client struct {
	socketPath string
	conn       net.Conn
}

func NewClient(socketPath string) *Client {
	return &Client{socketPath: socketPath}
}

func (c *Client) Connect() error {
	conn, err := net.DialTimeout("unix", c.socketPath, callTimeout)
	if err != nil {
		c.conn = nil
		return err
	}
	c.conn = conn
	return nil
}

func (c *Client) IsConnected() bool {
	return c.conn != nil
}

func (c *Client) Close() {
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
}

func (c *Client) CallRaw(cmd string, params interface{}) (json.RawMessage, error) {
	conn, err := net.DialTimeout("unix", c.socketPath, callTimeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(callTimeout)); err != nil {
		return nil, err
	}
	p, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	if err := json.NewEncoder(conn).Encode(Message{Command: cmd, Params: p}); err != nil {
		return nil, err
	}

	// Broadcasts can arrive on the command socket before its one reply.
	dec := json.NewDecoder(conn)
	for {
		var resp json.RawMessage
		if err := dec.Decode(&resp); err != nil {
			return nil, err
		}
		var header struct {
			Event string `json:"event"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(resp, &header); err != nil {
			return nil, err
		}
		if header.Event != "" {
			continue
		}
		if header.Error != "" {
			return nil, errors.New(header.Error)
		}
		return resp, nil
	}
}

// CallState requires the daemon to identify its active ASR provider.
func (c *Client) CallState(cmd string, params interface{}) (StateInfo, error) {
	var state StateInfo
	raw, err := c.CallRaw(cmd, params)
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, err
	}
	if state.Provider == "" {
		return state, errors.New("daemon did not report its active ASR provider")
	}
	return state, nil
}

func (c *Client) Call(cmd string, params interface{}) error {
	_, err := c.CallRaw(cmd, params)
	return err
}

// Listen starts a loop for receiving events
func (c *Client) Listen(handler func(Message)) {
	if c.conn == nil {
		return
	}
	defer c.Close()
	dec := json.NewDecoder(c.conn)
	for {
		var msg Message
		if err := dec.Decode(&msg); err != nil {
			return
		}
		if msg.Event != "" {
			handler(msg)
		}
	}
}
