// Package pairing asks a workspace to take this computer on, with the one-time
// link from the member's Computers page in Sabha: the computer waits there for
// the member to approve it, and the next poll collects the device credential,
// once.
package pairing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/basecamp/cli/output"

	"github.com/sabha-co/sabha-cli/internal/folders"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
	"github.com/sabha-co/sabha-cli/internal/version"
)

// A Request is what the computer tells Sabha about itself; the member sees it
// on the approval page.
type Request struct {
	Name      string              `json:"name"`
	Runtimes  []runtimes.Reported `json:"runtimes"`
	Folders   []folders.Folder    `json:"folders"`
	InstallID string              `json:"install_id"`
	// Join is the one-time link a member's Computers page shows, which makes
	// the pairing theirs.
	Join string `json:"join"`
}

// Opened is a pairing waiting for its member.
type Opened struct {
	PollSecret  string    `json:"poll_secret"`
	ExpiresAt   time.Time `json:"expires_at"`
	Interval    int       `json:"interval"`
	ApprovalURL string    `json:"approval_url"`
	CableURL    string    `json:"cable_url"`
}

// Approved is what the poll collects once the member approves.
type Approved struct {
	Credential string `json:"credential"`
	Device     struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"device"`
	CableURL                string `json:"cable_url"`
	MinimumConnectorVersion string `json:"minimum_connector_version"`
}

// AgainHint says where a member gets a new link once theirs is used up.
const AgainHint = "Copy the command from your Computers page in Sabha and run it again."

// A Client pairs with the workspace at BaseURL.
type Client struct {
	BaseURL string
	HTTP    *http.Client
	// MinInterval floors how often the poll asks, whatever Sabha says.
	MinInterval time.Duration
}

func New(baseURL string) *Client {
	return &Client{BaseURL: baseURL, HTTP: &http.Client{Timeout: 30 * time.Second}, MinInterval: time.Second}
}

// Open starts a pairing.
func (c *Client) Open(ctx context.Context, request Request) (*Opened, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}

	response, err := c.do(ctx, http.MethodPost, bytes.NewReader(body), "")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close() //nolint:errcheck // read in full or not needed

	if response.StatusCode != http.StatusCreated {
		return nil, c.refusal(response)
	}

	var opened Opened
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&opened); err != nil || opened.PollSecret == "" {
		return nil, output.ErrAPI(response.StatusCode, "Sabha's answer to the pairing request didn't make sense")
	}

	return &opened, nil
}

// Wait polls until the member approves the computer, the pairing expires, or
// ctx ends.
func (c *Client) Wait(ctx context.Context, opened *Opened) (*Approved, error) {
	interval := max(time.Duration(opened.Interval)*time.Second, c.MinInterval)

	for {
		approved, err := c.poll(ctx, opened)
		if approved != nil || err != nil {
			return approved, err
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
	}
}

// ResolveCableURL turns the cable address Sabha names, often a path on the
// workspace's own host, into the WebSocket URL to dial.
func ResolveCableURL(baseURL, cableURL string) (string, error) {
	base, err := url.Parse(baseURL + "/")
	if err != nil {
		return "", err
	}
	reference, err := url.Parse(cableURL)
	if err != nil || cableURL == "" {
		return "", errors.New("Sabha named no cable address") //nolint:staticcheck // Sabha is a name, and members read this
	}

	resolved := base.ResolveReference(reference)
	switch resolved.Scheme {
	case "https":
		resolved.Scheme = "wss"
	case "http":
		resolved.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", fmt.Errorf("Sabha's cable address %q isn't a WebSocket URL", cableURL) //nolint:staticcheck // Sabha is a name, and members read this
	}

	return resolved.String(), nil
}

func (c *Client) poll(ctx context.Context, opened *Opened) (*Approved, error) {
	response, err := c.do(ctx, http.MethodGet, nil, opened.PollSecret)
	if err != nil {
		var refused *output.Error
		if errors.As(err, &refused) && refused.Code == output.CodeNetwork {
			return nil, nil
		}
		return nil, err
	}
	defer response.Body.Close() //nolint:errcheck // read in full or not needed

	switch response.StatusCode {
	case http.StatusAccepted:
		return nil, nil
	case http.StatusOK:
		var approved Approved
		if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&approved); err != nil || approved.Credential == "" {
			return nil, output.ErrAPI(response.StatusCode, "Sabha approved this computer but sent no credential")
		}
		return &approved, nil
	case http.StatusGone:
		return nil, &output.Error{Code: output.CodeAuth, Message: "This pairing ended before it was approved.", Hint: AgainHint}
	default:
		return nil, c.refusal(response)
	}
}

func (c *Client) do(ctx context.Context, method string, body io.Reader, pollSecret string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.BaseURL+"/devices/pairing", body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", version.UserAgent())
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if pollSecret != "" {
		request.Header.Set("Authorization", "Bearer "+pollSecret)
	}

	response, err := c.HTTP.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &output.Error{Code: output.CodeNetwork, Message: "Couldn't reach " + c.BaseURL, Hint: "Check the address and your connection, then try again.", Retryable: true, Cause: err}
	}

	return response, nil
}

func (c *Client) refusal(response *http.Response) error {
	var answer struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, 16<<10)).Decode(&answer) // a refusal without a reason still refuses
	reason := strings.TrimSpace(answer.Error)
	if len(reason) > 300 {
		reason = reason[:300]
	}

	switch response.StatusCode {
	case http.StatusNotFound:
		// Sabha says why when it takes no computers: it has neither Claude
		// Code nor Codex added. Without a reason the address is wrong.
		if reason != "" {
			return &output.Error{Code: output.CodeNotFound, Message: c.BaseURL + " doesn't take computers yet.", Hint: reason}
		}
		return &output.Error{Code: output.CodeNotFound, Message: "There's no Sabha to pair with at " + c.BaseURL, Hint: "Check the address, and that an admin has let teammates code from Sabha, in Settings → Computers."}
	case http.StatusForbidden:
		// Sabha takes only a member's live link.
		return &output.Error{Code: output.CodeAuth, Message: firstNonEmpty(reason, "Sabha didn't take this link."), Hint: AgainHint}
	case http.StatusTooManyRequests:
		return &output.Error{Code: output.CodeRateLimit, Message: firstNonEmpty(reason, "Too many pairing requests."), Hint: "Try again in a few minutes.", Retryable: true}
	default:
		return output.ErrAPI(response.StatusCode, firstNonEmpty(reason, fmt.Sprintf("Sabha refused the pairing request (%s)", response.Status)))
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
