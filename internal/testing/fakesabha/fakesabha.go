// Package fakesabha plays the Sabha side of pairing and the device socket for
// tests: an httptest server for the pairing endpoints and an in-memory Action
// Cable transport that speaks for DeviceChannel. It follows
// app/controllers/devices/pairings_controller.rb and
// app/channels/device_channel.rb in sabha-ai.
package fakesabha

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	actioncable "github.com/basecamp/actioncable-client/go/v2"

	"github.com/sabha-co/sabha-cli/internal/version"
)

const (
	// Credential is the device credential approved pairings hand out.
	Credential = "sabha_device_0123456789abcdef" //nolint:gosec // a test credential no Sabha issues
	// Join is a member's one-time link, the only kind it takes.
	Join = "4fK9xQ2mPa7Z"
	// Channel is the channel the connector subscribes to.
	Channel = "DeviceChannel"

	wait = 5 * time.Second
)

// A Performed is one action the connector performed on its channel.
type Performed struct {
	Action string
	Data   map[string]any
}

// Sabha is one fake workspace.
type Sabha struct {
	Server *httptest.Server
	// MinimumVersion is the oldest connector the channel takes.
	MinimumVersion string
	// NoCodingApps plays a workspace where no admin has added Claude Code or
	// Codex, which takes no computers.
	NoCodingApps bool
	// Subprotocols are the ones the socket speaks, in its own preference, as
	// anycable-go lists them: the plain protocol first, then its extended one.
	Subprotocols []string

	mu         sync.Mutex
	requests   []map[string]any
	approved   bool
	expired    bool
	collected  bool
	refused    map[string]bool
	conns      []*conn
	dials      int
	negotiated string
	subscribed chan map[string]any
	performed  chan Performed
}

func New(t testing.TB) *Sabha {
	t.Helper()

	sabha := &Sabha{
		MinimumVersion: "0.2.0",
		Subprotocols:   []string{actioncable.SubprotocolV1JSON, "actioncable-v1-ext-json"},
		refused:        map[string]bool{},
		subscribed:     make(chan map[string]any, 16),
		performed:      make(chan Performed, 256),
	}
	sabha.Server = httptest.NewServer(http.HandlerFunc(sabha.serveHTTP))
	t.Cleanup(sabha.Server.Close)

	return sabha
}

// URL is the workspace's address.
func (s *Sabha) URL() string { return s.Server.URL }

// Requests are the pairing requests the connector made, as Sabha read them.
func (s *Sabha) Requests() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.requests...)
}

// Approve plays the member approving the computer.
func (s *Sabha) Approve() { s.mu.Lock(); s.approved = true; s.mu.Unlock() }

// Expire plays the pairing running out of time.
func (s *Sabha) Expire() { s.mu.Lock(); s.expired = true; s.mu.Unlock() }

// Revoke plays the member disconnecting the computer in Sabha, as
// Device#disconnect! does: the credential no longer gets in, and its
// sockets are closed remotely, told not to reconnect, without saying why.
func (s *Sabha) Revoke() {
	s.mu.Lock()
	s.refused[Credential] = true
	conns := append([]*conn(nil), s.conns...)
	s.conns = nil
	s.mu.Unlock()

	for _, conn := range conns {
		conn.send(map[string]any{"type": "disconnect", "reason": "remote", "reconnect": false})
		_ = conn.Close()
	}
}

// HangUp closes every socket the way a remote disconnect does, without
// refusing the credential.
func (s *Sabha) HangUp() {
	s.mu.Lock()
	conns := append([]*conn(nil), s.conns...)
	s.conns = nil
	s.mu.Unlock()

	for _, conn := range conns {
		conn.send(map[string]any{"type": "disconnect", "reason": "remote", "reconnect": false})
		_ = conn.Close()
	}
}

// Drop closes every open socket, as a network blip would.
func (s *Sabha) Drop() {
	s.mu.Lock()
	conns := append([]*conn(nil), s.conns...)
	s.conns = nil
	s.mu.Unlock()

	for _, conn := range conns {
		_ = conn.Close()
	}
}

// Dials counts the connections the connector opened.
func (s *Sabha) Dials() int { s.mu.Lock(); defer s.mu.Unlock(); return s.dials }

// Negotiated is the subprotocol the last connection settled on.
func (s *Sabha) Negotiated() string { s.mu.Lock(); defer s.mu.Unlock(); return s.negotiated }

// Transport is the cable transport that reaches this Sabha.
func (s *Sabha) Transport() actioncable.Transport { return transport{s} }

// Subscribed waits for the next subscription and returns its params.
func (s *Sabha) Subscribed(t testing.TB) map[string]any {
	t.Helper()
	select {
	case params := <-s.subscribed:
		return params
	case <-time.After(wait):
		t.Fatal("the connector never subscribed")
		return nil
	}
}

// Next waits for the next action the connector performs, skipping others.
func (s *Sabha) Next(t testing.TB, action string) map[string]any {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case performed := <-s.performed:
			if performed.Action == action {
				return performed.Data
			}
		case <-deadline:
			t.Fatalf("the connector never performed %s", action)
			return nil
		}
	}
}

// Send transmits a frame to the connector's subscription, as Device#transmit does.
func (s *Sabha) Send(t testing.TB, frame map[string]any) {
	t.Helper()
	s.mu.Lock()
	conns := append([]*conn(nil), s.conns...)
	s.mu.Unlock()

	for _, conn := range conns {
		if identifier := conn.identifier(); identifier != "" {
			conn.send(map[string]any{"identifier": identifier, "message": frame})
			return
		}
	}
	t.Fatal("no subscribed connector to send to")
}

func (s *Sabha) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/devices/pairing" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.NoCodingApps {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "Ask an admin to let teammates code from Sabha, in Settings → Computers, first."}) // a test server
		return
	}

	switch r.Method {
	case http.MethodPost:
		var request map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&request); err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		s.requests = append(s.requests, request)
		if request["join"] != Join {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "Run the command your Computers page in Sabha shows. Its link works once, within an hour."}) // a test server
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{ // a test server
			"poll_secret": "poll-secret", "expires_at": time.Now().Add(10 * time.Minute), "interval": 0,
			"approval_url": s.Server.URL + "/users/me/computers", "cable_url": "/cable",
		})
	case http.MethodGet:
		switch {
		case r.Header.Get("Authorization") != "Bearer poll-secret" || s.expired || s.collected:
			w.WriteHeader(http.StatusGone)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "expired"}) // a test server
		case s.approved:
			s.collected = true
			_ = json.NewEncoder(w).Encode(map[string]any{ // a test server
				"status": "approved", "credential": Credential, "device": map[string]any{"id": 7, "name": "Ada's MacBook"},
				"cable_url": "/cable", "minimum_connector_version": s.MinimumVersion,
			})
		default:
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "pending"}) // a test server
		}
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

type transport struct{ sabha *Sabha }

// negotiate picks the first subprotocol in this Sabha's own preference that
// the client offered, as anycable-go's upgrader does, or the sentinel when
// there is none in common.
func (s *Sabha) negotiate(offered []string) string {
	for _, spoken := range s.Subprotocols {
		for _, name := range offered {
			if name == spoken {
				return name
			}
		}
	}
	return actioncable.SubprotocolUnsupported
}

func (t transport) Dial(_ context.Context, _ string, options actioncable.DialOptions) (actioncable.Conn, error) {
	s := t.sabha
	conn := &conn{sabha: s, incoming: make(chan []byte, 256), closed: make(chan struct{})}

	s.mu.Lock()
	s.dials++
	conn.subprotocol = s.negotiate(options.Subprotocols)
	s.negotiated = conn.subprotocol
	credential := strings.TrimPrefix(options.Header.Get("Authorization"), "Bearer ")
	refused := credential != Credential || s.refused[credential]
	if !refused {
		s.conns = append(s.conns, conn)
	}
	s.mu.Unlock()

	if refused {
		conn.send(map[string]any{"type": "disconnect", "reason": "unauthorized", "reconnect": false})
		return conn, nil
	}

	conn.send(map[string]any{"type": "welcome"})
	go conn.ping()
	return conn, nil
}

type conn struct {
	sabha    *Sabha
	incoming chan []byte
	closed   chan struct{}
	once     sync.Once

	subprotocol string

	mu         sync.Mutex
	subscribed string
}

func (c *conn) Subprotocol() string { return c.subprotocol }

func (c *conn) Read(ctx context.Context) ([]byte, error) {
	select {
	case payload := <-c.incoming:
		return payload, nil
	case <-c.closed:
		select {
		case payload := <-c.incoming:
			return payload, nil
		default:
			return nil, io.EOF
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *conn) Write(_ context.Context, payload []byte) error {
	select {
	case <-c.closed:
		return io.ErrClosedPipe
	default:
	}

	var command struct {
		Command    string `json:"command"`
		Identifier string `json:"identifier"`
		Data       string `json:"data"`
	}
	if err := json.Unmarshal(payload, &command); err != nil {
		return nil
	}

	switch command.Command {
	case "subscribe":
		c.subscribe(command.Identifier)
	case "message":
		var data map[string]any
		if json.Unmarshal([]byte(command.Data), &data) == nil {
			action, _ := data["action"].(string)
			delete(data, "action")
			c.sabha.performed <- Performed{Action: action, Data: data}
		}
	}

	return nil
}

func (c *conn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *conn) subscribe(identifier string) {
	var params map[string]any
	if json.Unmarshal([]byte(identifier), &params) != nil || params["channel"] != Channel {
		c.send(map[string]any{"type": "reject_subscription", "identifier": identifier})
		return
	}

	connector, _ := params["version"].(string)
	if order, ok := version.Compare(connector, c.sabha.MinimumVersion); !ok || order < 0 {
		c.send(map[string]any{"identifier": identifier, "message": map[string]any{
			"type": "refused", "reason": "outdated", "minimum_version": c.sabha.MinimumVersion,
			"message": "This Sabha needs sabha " + c.sabha.MinimumVersion + " or newer. Run sabha upgrade, then sabha up.",
		}})
		c.send(map[string]any{"type": "reject_subscription", "identifier": identifier})
		return
	}

	c.mu.Lock()
	c.subscribed = identifier
	c.mu.Unlock()
	c.send(map[string]any{"type": "confirm_subscription", "identifier": identifier})
	c.sabha.subscribed <- params
}

func (c *conn) identifier() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.subscribed
}

func (c *conn) send(frame map[string]any) {
	payload, _ := json.Marshal(frame)
	select {
	case c.incoming <- payload:
	case <-c.closed:
	}
}

func (c *conn) ping() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.closed:
			return
		case now := <-ticker.C:
			c.send(map[string]any{"type": "ping", "message": now.Unix()})
		}
	}
}
