package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// Identifier says which person is behind a network address.
type Identifier interface {
	// Login returns the login of the person whose device has addr, or an error if the
	// address belongs to nobody it can vouch for.
	Login(ctx context.Context, addr string) (string, error)
}

// Tailscale identifies peers by asking the machine's own tailscaled who holds an address.
// The answer comes from the coordination server's signed node list, not from anything the
// peer sends, so it can't be claimed by a request.
type Tailscale struct {
	client *http.Client

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	login string
	until time.Time
}

// NewTailscale returns an Identifier that asks tailscaled's local API at socket.
func NewTailscale(socket string) *Tailscale {
	return &Tailscale{
		cache: map[string]cached{},
		client: &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socket)
				},
			},
		},
	}
}

// Login implements Identifier.
func (t *Tailscale) Login(ctx context.Context, addr string) (string, error) {
	t.mu.Lock()
	c, ok := t.cache[addr]
	t.mu.Unlock()
	if ok && time.Now().Before(c.until) {
		return c.login, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://local-tailscaled.sock/localapi/v0/whois?addr="+url.QueryEscape(addr), nil)
	if err != nil {
		return "", err
	}
	res, err := t.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("web: can't ask tailscaled who is connecting: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("web: tailscaled doesn't know %s (status %d)", addr, res.StatusCode)
	}
	var who struct {
		Node struct {
			Tags []string
		}
		UserProfile struct {
			LoginName string
		}
	}
	if err := json.NewDecoder(res.Body).Decode(&who); err != nil {
		return "", err
	}
	// A tagged device is a machine, not a person: it has no owner to be.
	if len(who.Node.Tags) > 0 || who.UserProfile.LoginName == "" {
		return "", errors.New("web: the peer is a tagged device, not a person")
	}
	// Cached briefly: a device removed from the network stops being served within a minute.
	t.mu.Lock()
	t.cache[addr] = cached{who.UserProfile.LoginName, time.Now().Add(time.Minute)}
	t.mu.Unlock()
	return who.UserProfile.LoginName, nil
}
