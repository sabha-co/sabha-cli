package folders

import (
	"context"
	"testing"
)

func TestReportedOriginsCarryNoSignInAndNameTheHostAnAliasStandsFor(t *testing.T) {
	hosts := func(_ context.Context, alias string) string {
		if alias == "github-work" {
			return "github.com"
		}
		return alias
	}
	cases := []struct{ remote, want string }{
		{"https://user:token@github.com/acme/billing.git", "https://github.com/acme/billing.git"},
		{"https://token@gitlab.com/acme/billing", "https://gitlab.com/acme/billing"},
		{"git@github-work:acme/billing.git", "git@github.com:acme/billing.git"},
		{"github-work:acme/billing.git", "github.com:acme/billing.git"},
		{"ssh://git:secret@github-work:2222/acme/billing.git", "ssh://git@github.com:2222/acme/billing.git"},
		{"git@github.com:acme/billing.git", "git@github.com:acme/billing.git"},
		{"https://github-work/acme/billing.git", "https://github-work/acme/billing.git"},
		{"/srv/git/billing.git", "/srv/git/billing.git"},
		{"../billing", "../billing"},
	}
	for _, c := range cases {
		if got := Reported(context.Background(), c.remote, hosts); got != c.want {
			t.Errorf("Reported(%q) = %q, want %q", c.remote, got, c.want)
		}
	}
}

func TestTheHostAnAliasStandsForIsReadFromSSHsSettings(t *testing.T) {
	settings := "user git\nhostname github.com\nport 22\n"
	if got := hostIn(settings, "github-work"); got != "github.com" {
		t.Errorf("hostIn = %q", got)
	}
	if got := hostIn("hostname -oProxyCommand=touch\n", "github-work"); got != "github-work" {
		t.Errorf("hostIn took %q, which isn't a host", got)
	}
}
