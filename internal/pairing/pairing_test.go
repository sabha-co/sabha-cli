package pairing

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/basecamp/cli/output"

	"github.com/sabha-co/sabha-cli/internal/folders"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
	"github.com/sabha-co/sabha-cli/internal/testing/fakesabha"
)

func TestPairingReportsTheComputerPollsAndCollectsTheCredentialOnceApproved(t *testing.T) {
	sabha := fakesabha.New(t)
	client := New(sabha.URL())
	client.MinInterval = 10 * time.Millisecond

	opened, err := client.Open(context.Background(), Request{
		Name: "Ada's MacBook", Folders: []folders.Folder{{Path: "~/code/app", Origin: "git@github.com:acme/app.git"}}, InstallID: "0123", Join: fakesabha.Join,
		Runtimes: []runtimes.Reported{{Name: "claude", Version: "2.1.353", SignedIn: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := sabha.Requests()[0]
	if request["name"] != "Ada's MacBook" || request["install_id"] != "0123" || request["join"] != fakesabha.Join {
		t.Errorf("Sabha read %v", request)
	}
	if runtime := request["runtimes"].([]any)[0].(map[string]any); runtime["signed_in"] != true {
		t.Errorf("Sabha read runtimes %v", request["runtimes"])
	}
	if folder := request["folders"].([]any)[0].(map[string]any); folder["path"] != "~/code/app" || folder["origin"] != "git@github.com:acme/app.git" {
		t.Errorf("Sabha read folders %v", request["folders"])
	}

	go func() { time.Sleep(50 * time.Millisecond); sabha.Approve() }()
	approved, err := client.Wait(context.Background(), opened)
	if err != nil {
		t.Fatal(err)
	}
	if approved.Credential != fakesabha.Credential || approved.Device.ID != 7 {
		t.Errorf("approved = %+v", approved)
	}

	if _, err := client.Wait(context.Background(), opened); err == nil {
		t.Error("a second poll collected the credential again")
	}
}

func TestAnExpiredPairingEndsWithAMessage(t *testing.T) {
	sabha := fakesabha.New(t)
	client := New(sabha.URL())
	client.MinInterval = 10 * time.Millisecond

	opened, err := client.Open(context.Background(), Request{Name: "Ada's MacBook", Join: fakesabha.Join})
	if err != nil {
		t.Fatal(err)
	}
	sabha.Expire()

	_, err = client.Wait(context.Background(), opened)
	var refused *output.Error
	if !errors.As(err, &refused) || refused.Message != "This pairing ended before it was approved." {
		t.Fatalf("Wait = %v, want the pairing-ended message", err)
	}
}

func TestARefusedPairingSaysWhy(t *testing.T) {
	sabha := fakesabha.New(t)

	_, err := New(sabha.URL()).Open(context.Background(), Request{Name: "Ada's MacBook", Join: "used-up"})
	var used *output.Error
	if !errors.As(err, &used) || used.Code != output.CodeAuth || !strings.Contains(used.Message, "Its link works once") || used.Hint != AgainHint {
		t.Fatalf("Open with a used link = %v, want Sabha's reason", err)
	}

	_, err = New(sabha.URL()+"/elsewhere").Open(context.Background(), Request{Name: "Ada's MacBook", Join: fakesabha.Join})
	var refused *output.Error
	if !errors.As(err, &refused) || refused.Code != output.CodeNotFound || !strings.Contains(refused.Hint, "Check the address") {
		t.Fatalf("Open at the wrong address = %v, want not found", err)
	}

	sabha.NoCodingApps = true
	_, err = New(sabha.URL()).Open(context.Background(), Request{Name: "Ada's MacBook", Join: fakesabha.Join})
	if !errors.As(err, &refused) || refused.Code != output.CodeNotFound || refused.Hint != "Ask an admin to let teammates code from Sabha, in Settings → Computers, first." {
		t.Fatalf("Open where coding is off = %v, want Sabha's reason", err)
	}
}

func TestResolveCableURL(t *testing.T) {
	cases := []struct{ base, cable, want string }{
		{"https://sabha.example.com", "/cable", "wss://sabha.example.com/cable"},
		{"https://app.sabha.co/1000001", "/1000001/cable?wid=1000001", "wss://app.sabha.co/1000001/cable?wid=1000001"},
		{"http://localhost:3000", "ws://localhost:8080/cable", "ws://localhost:8080/cable"},
		{"https://sabha.example.com", "https://cable.example.com/cable", "wss://cable.example.com/cable"},
	}
	for _, c := range cases {
		if got, err := ResolveCableURL(c.base, c.cable); err != nil || got != c.want {
			t.Errorf("ResolveCableURL(%q, %q) = %q, %v; want %q", c.base, c.cable, got, err, c.want)
		}
	}
	if _, err := ResolveCableURL("https://sabha.example.com", ""); err == nil {
		t.Error("an empty cable address resolved")
	}
}
