package cable

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	actioncable "github.com/basecamp/actioncable-client/go/v2"

	"github.com/sabha-co/sabha-cli/internal/folders"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
	"github.com/sabha-co/sabha-cli/internal/testing/fakesabha"
)

func socketFor(sabha *fakesabha.Sabha, credential string, frames chan Frame) *Socket {
	return New(Options{
		URL:        "ws://localhost/cable",
		Credential: credential,
		Version:    "0.2.0",
		Folders:    []folders.Folder{{Path: "~/code/app", Origin: "git@github.com:acme/app.git"}},
		Runtimes: func(context.Context) []runtimes.Reported {
			return []runtimes.Reported{{Name: "claude", Version: "2.1.353", SignedIn: true}}
		},
		Running:   func() []int64 { return []int64{41} },
		OnFrame:   func(frame Frame) { frames <- frame },
		Heartbeat: time.Hour,
		ClientOptions: []actioncable.Option{
			actioncable.WithTransport(sabha.Transport()),
			actioncable.WithBackoff(5*time.Millisecond, 20*time.Millisecond),
		},
	})
}

func run(t *testing.T, socket *Socket) (context.CancelFunc, chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- socket.Run(ctx) }()
	t.Cleanup(cancel)
	return cancel, done
}

func ended(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't return")
		return nil
	}
}

func TestTheSocketSubscribesReportsItsRunningTasksAndHandsOnFrames(t *testing.T) {
	sabha := fakesabha.New(t)
	frames := make(chan Frame, 4)
	cancel, done := run(t, socketFor(sabha, fakesabha.Credential, frames))

	params := sabha.Subscribed(t)
	if got := sabha.Negotiated(); got != SubprotocolExtended {
		t.Errorf("spoke %q; AnyCable keeps a computer's presence only on %q", got, SubprotocolExtended)
	}
	folder := params["folders"].([]any)[0].(map[string]any)
	if params["channel"] != "DeviceChannel" || params["version"] != "0.2.0" || params["runtimes"].([]any)[0].(map[string]any)["name"] != "claude" ||
		folder["path"] != "~/code/app" || folder["origin"] != "git@github.com:acme/app.git" {
		t.Errorf("subscribed with %v", params)
	}
	if ids := sabha.Next(t, "running_tasks")["task_ids"].([]any); len(ids) != 1 || ids[0] != float64(41) {
		t.Errorf("reported running tasks %v", ids)
	}

	sabha.Send(t, map[string]any{"type": "task", "task_id": 12, "folder": "~/code/app"})
	select {
	case frame := <-frames:
		if frame.Type != "task" || frame.TaskID != 12 || len(frame.Raw) == 0 {
			t.Errorf("frame = %+v", frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no frame arrived")
	}

	cancel()
	if err := ended(t, done); err != nil {
		t.Errorf("Run after cancel = %v, want nil", err)
	}
}

func TestAServerWithoutTheExtendedProtocolStopsTheSocket(t *testing.T) {
	sabha := fakesabha.New(t)
	sabha.Subprotocols = []string{actioncable.SubprotocolV1JSON}
	_, done := run(t, socketFor(sabha, fakesabha.Credential, make(chan Frame, 4)))

	if err := ended(t, done); !errors.Is(err, actioncable.ErrUnsupportedSubprotocol) {
		t.Fatalf("Run = %v, want ErrUnsupportedSubprotocol", err)
	}
	if dials := sabha.Dials(); dials != 1 {
		t.Errorf("dialed %d times; a server that can't speak it won't learn to", dials)
	}
}

func TestADroppedSocketReconnectsResubscribesAndReportsItsRunningTasksAgain(t *testing.T) {
	sabha := fakesabha.New(t)
	online := make(chan bool, 4)
	socket := socketFor(sabha, fakesabha.Credential, make(chan Frame, 4))
	socket.options.OnOnline = func(reconnected bool) { online <- reconnected }
	run(t, socket)

	sabha.Subscribed(t)
	sabha.Next(t, "running_tasks")
	if <-online {
		t.Error("the first subscription counted as a reconnect")
	}

	sabha.Drop()
	sabha.Subscribed(t)
	sabha.Next(t, "running_tasks")
	if !<-online {
		t.Error("the subscription after a drop didn't count as a reconnect")
	}
	if dials := sabha.Dials(); dials != 2 {
		t.Errorf("dialed %d times, want 2", dials)
	}
}

func TestHeartbeatsKeepFlowingWhileNothingElseIsSaid(t *testing.T) {
	sabha := fakesabha.New(t)
	var asked atomic.Int32
	socket := socketFor(sabha, fakesabha.Credential, make(chan Frame, 4))
	socket.options.Heartbeat = 20 * time.Millisecond
	runtimesAsked := socket.options.Runtimes
	socket.options.Runtimes = func(ctx context.Context) []runtimes.Reported { asked.Add(1); return runtimesAsked(ctx) }
	run(t, socket)

	for range 3 {
		if heartbeat := sabha.Next(t, "heartbeat"); heartbeat["runtimes"] == nil {
			t.Errorf("a heartbeat without runtimes: %v", heartbeat)
		}
	}
	if asked.Load() < 4 {
		t.Errorf("runtimes asked %d times; each heartbeat should look again", asked.Load())
	}
}

func TestARefusedCredentialStopsTheSocketForGood(t *testing.T) {
	sabha := fakesabha.New(t)
	_, done := run(t, socketFor(sabha, fakesabha.Credential, make(chan Frame, 4)))
	sabha.Subscribed(t)

	sabha.Revoke()
	if err := ended(t, done); !errors.Is(err, ErrRefused) {
		t.Fatalf("Run after the credential was revoked = %v, want ErrRefused", err)
	}
	if dials := sabha.Dials(); dials != 2 {
		t.Errorf("dialed %d times; it should dial once more to hear the refusal, and no more", dials)
	}

	_, done = run(t, socketFor(sabha, "sabha_device_someone-elses", make(chan Frame, 4)))
	if err := ended(t, done); !errors.Is(err, ErrRefused) {
		t.Fatalf("Run with an unknown credential = %v, want ErrRefused", err)
	}
}

func TestAHangUpWithoutARefusalReconnects(t *testing.T) {
	sabha := fakesabha.New(t)
	run(t, socketFor(sabha, fakesabha.Credential, make(chan Frame, 4)))
	sabha.Subscribed(t)

	sabha.HangUp()
	sabha.Subscribed(t)
}

func TestAnOutdatedConnectorStopsWithSabhasMessage(t *testing.T) {
	sabha := fakesabha.New(t)
	sabha.MinimumVersion = "0.10.0"
	_, done := run(t, socketFor(sabha, fakesabha.Credential, make(chan Frame, 4)))

	var outdated *OutdatedError
	if err := ended(t, done); !errors.As(err, &outdated) {
		t.Fatalf("Run = %v, want an OutdatedError", err)
	}
}

func TestPerformIsRefusedWhileTheSocketIsDown(t *testing.T) {
	socket := New(Options{})
	if err := socket.Perform(context.Background(), "progress", nil); !errors.Is(err, actioncable.ErrNotConnected) {
		t.Errorf("Perform before Run = %v, want ErrNotConnected", err)
	}
}
