// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/client"

	"github.com/afterfault/openbase/internal/config"
)

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, p := range s {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

// The networks a daemon can still give sandboxes: its pools split into
// networks, less those other networks hold. A stock daemon has 31.
func TestFreeNetworks(t *testing.T) {
	raised := []system.NetworkAddressPool{{Base: netip.MustParsePrefix("10.200.0.0/16"), Size: 24}}
	for _, c := range []struct {
		name  string
		pools []system.NetworkAddressPool
		taken []netip.Prefix
		want  int
	}{
		{"stock daemon, nothing else", dockerDefaultPools, nil, 31},
		// docker0, the compose network and the installation's session
		// network: what a Compose stack holds before any session.
		{"stock daemon, a stack", dockerDefaultPools, prefixes("172.17.0.0/16", "172.18.0.0/16", "172.19.0.0/16"), 28},
		{"stock daemon, /20s from the 192.168 pool", dockerDefaultPools, prefixes("172.17.0.0/16", "192.168.0.0/20", "192.168.16.0/20"), 28},
		// One network set by hand inside a pool network takes that network.
		{"a /24 inside a /16 network", dockerDefaultPools, prefixes("172.20.5.0/24", "172.20.9.0/24"), 30},
		// A wide subnet takes every network it covers.
		{"a /12 over the 172 pools", dockerDefaultPools, prefixes("172.16.0.0/12"), 16},
		{"raised pools", raised, prefixes("172.17.0.0/16", "10.200.0.0/24"), 255},
		{"a /8 over the pool, and ipv6", raised, prefixes("10.0.0.0/8", "fd00::/64"), 0},
		{"outside every pool", raised, prefixes("192.0.2.0/24", "10.201.0.0/16"), 256},
		{"ipv6 pools are not counted", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("fd00::/48"), Size: 64}}, nil, 0},
		{"size above /32", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("10.0.0.0/24"), Size: 33}}, nil, 0},
		{"size below the base", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("10.0.0.0/24"), Size: 16}}, nil, 0},
		{"zero pool", []system.NetworkAddressPool{{}}, nil, 0},
		{"huge pool is capped", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("0.0.0.0/0"), Size: 32}}, nil, 1 << 16},
		{"invalid subnets ignored", raised, []netip.Prefix{{}, netip.MustParsePrefix("10.200.3.0/24")}, 255},
		{"more taken than the pool holds", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("10.1.0.0/23"), Size: 24}}, prefixes("10.0.0.0/8", "10.1.0.0/16"), 0},
	} {
		if got := freeNetworks(c.pools, c.taken); got != c.want {
			t.Errorf("%s: %d free networks, want %d", c.name, got, c.want)
		}
	}
}

func TestPoolsExhausted(t *testing.T) {
	for err, want := range map[error]bool{
		nil: false,
		errors.New("Error response from daemon: could not find an available, non-overlapping IPv4 address pool among the defaults to assign to the network"): true,
		errors.New("all predefined address pools have been fully subnetted"):                                                                                 true,
		errors.New("network with name x already exists"):                                                                                                     false,
	} {
		if got := poolsExhausted(err); got != want {
			t.Errorf("poolsExhausted(%v) = %v", err, got)
		}
	}
}

// A network create that finds the address pools full waits for this
// process's own network removals in flight and tries again as they finish;
// with none in flight, or for any other error, it fails at once.
func TestCreateWaitingForDrops(t *testing.T) {
	full := errors.New("Error response from daemon: all predefined address pools have been fully subnetted")
	failing := func(n int, err error) (func() error, *int) {
		calls := 0
		return func() error {
			calls++
			if calls <= n {
				return err
			}
			return nil
		}, &calls
	}

	d := &Driver{}
	d.dropping.Add(1)
	create, calls := failing(2, full)
	if err := d.createWaitingForDrops(t.Context(), create); err != nil || *calls != 3 {
		t.Fatalf("with a removal in flight: %v after %d calls; want success on the third", err, *calls)
	}

	// The removal ends while the pools stay full: the create gives up.
	go func() { time.Sleep(300 * time.Millisecond); d.dropping.Add(-1) }()
	create, calls = failing(1000, full)
	began := time.Now()
	if err := d.createWaitingForDrops(t.Context(), create); !errors.Is(err, full) || *calls < 2 || time.Since(began) > 5*time.Second {
		t.Fatalf("pools still full once the removal ended: %v after %d calls in %s", err, *calls, time.Since(began))
	}

	create, calls = failing(1, full)
	if err := d.createWaitingForDrops(t.Context(), create); !errors.Is(err, full) || *calls != 1 {
		t.Fatalf("no removal in flight: %v after %d calls; want one call", err, *calls)
	}
	d.dropping.Add(1)
	other := errors.New("Error response from daemon: permission denied")
	create, calls = failing(1, other)
	if err := d.createWaitingForDrops(t.Context(), create); !errors.Is(err, other) || *calls != 1 {
		t.Fatalf("another error: %v after %d calls; want one call", err, *calls)
	}
}

// fakeDaemon answers the Docker API calls a session network's create makes:
// the first full creates fail on the address pools, then they succeed.
func fakeDaemon(t *testing.T, full int) (*Driver, *atomic.Int32) {
	t.Helper()
	var creates atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", client.MaxAPIVersion)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			_, _ = w.Write([]byte("OK"))
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = w.Write([]byte(`{"NCPU":8,"MemTotal":8342253568}`))
		case strings.HasSuffix(r.URL.Path, "/networks/create"):
			if creates.Add(1) <= int32(full) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"all predefined address pools have been fully subnetted"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"n1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	c, err := client.New(client.WithHost("tcp://" + strings.TrimPrefix(srv.URL, "http://")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	d := &Driver{c: c, cfg: config.Config{SessionNetwork: "openbase-sessions"}}
	d.iso.located = true // the control plane runs on the host
	return d, &creates
}

// A sandbox's network create that finds the address pools full while this
// process removes a session network waits for the removal and succeeds.
func TestPrepareNetworkWaitsForDrops(t *testing.T) {
	d, creates := fakeDaemon(t, 2)
	d.dropping.Add(1)
	if err := d.prepareNetwork(t.Context(), "openbase-sessions-s1", "http://control:8080"); err != nil || creates.Load() != 3 {
		t.Fatalf("prepareNetwork with a removal in flight: %v after %d creates; want success on the third", err, creates.Load())
	}
}

// Host names the daemon address the client uses, so admission can tell a
// local socket from a daemon reached over the network.
func TestHostReportsTheDaemon(t *testing.T) {
	d, _ := fakeDaemon(t, 0)
	h, err := d.Host(t.Context())
	if err != nil || h.CPUs != 8 || !strings.HasPrefix(h.Daemon, "tcp://") {
		t.Fatalf("Host = %+v, %v; want 8 CPUs and the tcp:// daemon", h, err)
	}
}
