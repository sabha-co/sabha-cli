// Package cable holds a paired computer's socket to its workspace: the one
// outbound connection Sabha sends tasks down and the computer reports on. It
// carries the device credential as a bearer header on every dial, reconnects
// on its own, and stops for good when Sabha refuses the credential.
package cable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	actioncable "github.com/basecamp/actioncable-client/go/v2"

	"github.com/sabha-co/sabha-cli/internal/folders"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
)

// Channel is the Rails channel a device subscribes to.
const Channel = "DeviceChannel"

// DefaultHeartbeat is how often the connector tells Sabha it's still here, so
// a task stays running through a long silent build.
const DefaultHeartbeat = 60 * time.Second

// ErrRefused means Sabha no longer takes this computer's credential: it was
// disconnected there, or its owner left.
var ErrRefused = errors.New("sabha refused this computer's credential")

// An OutdatedError means Sabha needs a newer connector.
type OutdatedError struct {
	Message string
}

func (e *OutdatedError) Error() string { return e.Message }

// A Frame is one message Sabha sent this computer. Raw keeps it whole for the
// code that handles its type.
type Frame struct {
	Type   string          `json:"type"`
	TaskID int64           `json:"task_id"`
	Raw    json.RawMessage `json:"-"`
}

// Options configure a socket.
type Options struct {
	URL        string
	Credential string
	Version    string
	// Folders are the repositories this computer serves, reported on subscribe.
	Folders []folders.Folder
	// Runtimes is asked on subscribe and with every heartbeat.
	Runtimes func(context.Context) []runtimes.Reported
	// Running names the tasks this computer is still running, told to Sabha
	// on every fresh subscription.
	Running func() []int64
	// OnFrame gets every frame Sabha sends, in order, on Run's goroutine.
	OnFrame func(Frame)
	// OnOnline is told each time the subscription is confirmed.
	OnOnline  func(reconnected bool)
	Heartbeat time.Duration
	Logger    *slog.Logger
	// ClientOptions add to the Action Cable client's, for tests: a transport
	// and a shorter backoff.
	ClientOptions []actioncable.Option
}

// A Socket is one computer's connection to one workspace.
type Socket struct {
	options Options
	logger  *slog.Logger

	mu           sync.Mutex
	subscription *actioncable.Subscription
}

func New(options Options) *Socket {
	if options.Heartbeat <= 0 {
		options.Heartbeat = DefaultHeartbeat
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Socket{options: options, logger: logger}
}

// Run holds the socket until ctx ends, which returns nil, or Sabha refuses the
// computer, which returns ErrRefused or an *OutdatedError.
//
// Sabha hangs up on a computer disconnected there without saying why, telling
// it not to reconnect; only the next dial learns the credential is refused. So
// a hang-up like that dials once more, after a pause, to hear the verdict.
func (s *Socket) Run(ctx context.Context) error {
	pause := time.Second
	for {
		err := s.connect(ctx)

		var disconnect *actioncable.DisconnectError
		if !errors.As(err, &disconnect) || disconnect.Reconnect || refused(err) {
			return explain(ctx, err)
		}
		s.logger.Info("Sabha closed the connection; checking it still takes this computer", "reason", disconnect.Reason)

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pause):
		}
		pause = min(pause*2, time.Minute)
	}
}

// connect holds one Action Cable client until it stops, and says why.
func (s *Socket) connect(ctx context.Context) error {
	settings := []actioncable.Option{
		actioncable.WithHeaderFunc(func(context.Context) (http.Header, error) {
			return http.Header{"Authorization": {"Bearer " + s.options.Credential}}, nil
		}),
		actioncable.WithStopOnError(refused),
		actioncable.WithBackoff(time.Second, time.Minute),
		actioncable.WithLogger(slogLogger{s.logger}),
		// The only one offered: anycable-go picks by its own preference, which
		// puts the plain protocol first, and Sabha always runs behind it.
		actioncable.WithProtocols(extended{}),
	}
	client := actioncable.New(s.options.URL, append(settings, s.options.ClientOptions...)...)
	defer client.Close() //nolint:errcheck // done with the client whatever closing it says

	if err := client.Connect(ctx); err != nil {
		return err
	}

	confirmed := make(chan bool, 4)
	subscription, err := client.Subscribe(ctx, actioncable.Identifier{
		Channel: Channel,
		Params:  actioncable.Params{"version": s.options.Version, "runtimes": s.options.Runtimes(ctx), "folders": s.options.Folders},
	}, actioncable.OnConnected(func(reconnected bool) { confirmed <- reconnected }))
	if err != nil {
		return err
	}
	s.hold(subscription)
	defer s.hold(nil)

	ticker := time.NewTicker(s.options.Heartbeat)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-client.Done():
			return client.Err()
		case reconnected := <-confirmed:
			s.online(ctx, subscription, reconnected)
		case message, ok := <-subscription.Messages():
			if !ok {
				return firstError(client.Err(), subscription.Err())
			}
			if err := s.receive(message); err != nil {
				return err
			}
		case <-ticker.C:
			s.perform(ctx, subscription, "heartbeat", map[string]any{"runtimes": s.options.Runtimes(ctx)})
		}
	}
}

// Perform sends one action on the socket, like a task's progress. It fails
// with actioncable.ErrNotConnected while the socket is down.
func (s *Socket) Perform(ctx context.Context, action string, data map[string]any) error {
	s.mu.Lock()
	subscription := s.subscription
	s.mu.Unlock()

	if subscription == nil {
		return actioncable.ErrNotConnected
	}
	return subscription.Perform(ctx, action, data)
}

func (s *Socket) hold(subscription *actioncable.Subscription) {
	s.mu.Lock()
	s.subscription = subscription
	s.mu.Unlock()
}

// online tells a fresh subscription which tasks are still running here, so
// Sabha pauses the ones lost with the old socket.
func (s *Socket) online(ctx context.Context, subscription *actioncable.Subscription, reconnected bool) {
	running := s.options.Running()
	if running == nil {
		running = []int64{}
	}
	s.perform(ctx, subscription, "running_tasks", map[string]any{"task_ids": running})

	if s.options.OnOnline != nil {
		s.options.OnOnline(reconnected)
	}
}

func (s *Socket) receive(message actioncable.Message) error {
	var frame Frame
	if err := message.Unmarshal(&frame); err != nil || frame.Type == "" {
		s.logger.Warn("ignoring a frame that isn't one", "frame", truncate(message.String()))
		return nil
	}
	frame.Raw = json.RawMessage(message)

	if frame.Type == "refused" {
		return refusedFrame(frame)
	}
	s.options.OnFrame(frame)
	return nil
}

func (s *Socket) perform(ctx context.Context, subscription *actioncable.Subscription, action string, data map[string]any) {
	if err := subscription.Perform(ctx, action, data); err != nil && !errors.Is(err, actioncable.ErrNotConnected) && ctx.Err() == nil {
		s.logger.Warn("sending "+action, "error", err)
	}
}

// refused tells the client which failures retrying can't fix.
func refused(err error) bool {
	var disconnect *actioncable.DisconnectError
	if errors.As(err, &disconnect) && disconnect.Reason == actioncable.ReasonUnauthorized {
		return true
	}
	var handshake *actioncable.HandshakeError
	return errors.As(err, &handshake) && (handshake.StatusCode == http.StatusUnauthorized || handshake.StatusCode == http.StatusForbidden)
}

func explain(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil, err == nil:
		return nil
	case refused(err):
		return ErrRefused
	case errors.Is(err, actioncable.ErrRejected):
		return &OutdatedError{Message: "This Sabha turned the connection down; it may need a newer sabha. Run sabha upgrade, then sabha up."}
	default:
		return err
	}
}

func refusedFrame(frame Frame) error {
	var refusal struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(frame.Raw, &refusal) // a refusal is final whatever it says
	if refusal.Message == "" {
		refusal.Message = "This Sabha needs a newer sabha. Run sabha upgrade, then sabha up."
	}
	return &OutdatedError{Message: truncate(refusal.Message)}
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func truncate(text string) string {
	if len(text) > 300 {
		return text[:300]
	}
	return text
}

type slogLogger struct{ logger *slog.Logger }

func (l slogLogger) Printf(format string, args ...any) {
	l.logger.Debug("cable", "detail", fmt.Sprintf(format, args...))
}
