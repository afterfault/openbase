// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// Replica identifies this control-plane process among the replicas sharing
// one Postgres database.
type Replica struct {
	// ID is the replica name (OPENBASE_REPLICA_ID, else the host name). A
	// restarted process with the same name reclaims its sessions at once.
	ID string
	// Lease is how long a replica may miss heartbeats before the others
	// adopt its sessions and leader work (OPENBASE_REPLICA_LEASE).
	Lease time.Duration
}

// WarmPool is one pool of pre-started sandboxes (OPENBASE_WARM_POOLS).
type WarmPool struct {
	Name         string
	Size         int // target ready sandboxes when idle
	Min, Max     int // scaler bounds
	Headless     bool
	Viewport     contract.Viewport
	RuntimeClass string // Kubernetes runtime class; empty uses the installation default
	MaxAge       time.Duration
	// Ratio scales the pool with load: desired is at least Ratio × live
	// sessions, and at least the claims of the last minute.
	Ratio float64
}

// Starts is how session starts cope with a busy host.
type Starts struct {
	// TimeoutMax caps the start timeout when it grows with host load
	// (OPENBASE_SESSION_START_TIMEOUT_MAX). Equal to StartTimeout, the
	// timeout does not grow.
	TimeoutMax time.Duration
	// Attempts is how many sandboxes one create may try before it fails
	// (OPENBASE_SESSION_START_ATTEMPTS). A sandbox that misses its start
	// deadline, or exits while starting, is replaced by a fresh one.
	Attempts int
}

// StartTimeoutUnder is the start timeout on a host whose run queue per CPU
// is load: OPENBASE_SESSION_START_TIMEOUT on a host with a CPU to spare,
// stretched in proportion to the load above one per CPU, up to
// OPENBASE_SESSION_START_TIMEOUT_MAX.
func (c Config) StartTimeoutUnder(load float64) time.Duration {
	t := c.StartTimeout
	if load > 1 && c.Starts.TimeoutMax > t {
		t = min(time.Duration(float64(t)*load), c.Starts.TimeoutMax)
	}
	return t
}

// StartTimeoutLimit is the longest start timeout this installation uses.
func (c Config) StartTimeoutLimit() time.Duration { return max(c.StartTimeout, c.Starts.TimeoutMax) }

// Pools holds the warm pool settings.
type Pools struct {
	Pools []WarmPool
	// Parallel bounds concurrent sandbox starts per pool.
	Parallel int
}

func scaleSettings(c *Config) error {
	c.Replica.ID = setting("REPLICA_ID", "")
	if c.Replica.ID == "" {
		h, err := os.Hostname()
		if err != nil || h == "" {
			h = "openbase"
		}
		c.Replica.ID = h
	}
	if len(c.Replica.ID) > 128 || strings.ContainsAny(c.Replica.ID, " :\r\n\x00") {
		return errors.New("invalid OPENBASE_REPLICA_ID")
	}
	var err error
	if c.Replica.Lease, err = time.ParseDuration(setting("REPLICA_LEASE", "10s")); err != nil || c.Replica.Lease < time.Second || c.Replica.Lease > 10*time.Minute {
		return errors.New("OPENBASE_REPLICA_LEASE must be a duration from 1s to 10m")
	}
	if c.Warm.Parallel, err = strconv.Atoi(setting("WARM_POOL_PARALLEL", "2")); err != nil || c.Warm.Parallel < 1 || c.Warm.Parallel > 64 {
		return errors.New("OPENBASE_WARM_POOL_PARALLEL must be 1 to 64")
	}
	if c.Starts.Attempts, err = strconv.Atoi(setting("SESSION_START_ATTEMPTS", "2")); err != nil || c.Starts.Attempts < 1 || c.Starts.Attempts > 10 {
		return errors.New("OPENBASE_SESSION_START_ATTEMPTS must be 1 to 10")
	}
	c.Starts.TimeoutMax = 4 * c.StartTimeout
	if v := setting("SESSION_START_TIMEOUT_MAX", ""); v != "" {
		if c.Starts.TimeoutMax, err = time.ParseDuration(v); err != nil || c.Starts.TimeoutMax < c.StartTimeout {
			return errors.New("OPENBASE_SESSION_START_TIMEOUT_MAX must be a duration no shorter than OPENBASE_SESSION_START_TIMEOUT")
		}
	}
	spec := setting("WARM_POOLS", "")
	if n := setting("WARM_POOL_SIZE", ""); n != "" {
		if spec != "" {
			return errors.New("set OPENBASE_WARM_POOLS or OPENBASE_WARM_POOL_SIZE, not both")
		}
		size, err := strconv.Atoi(n)
		if err != nil || size < 0 {
			return errors.New("OPENBASE_WARM_POOL_SIZE must be a whole number, 0 for no pool")
		}
		// 0 is no pool, so nothing is claimed from browsers an earlier
		// size left behind; the shorthand pool grows with demand, up to 4x
		// its size.
		if size > 0 {
			spec = fmt.Sprintf("default:size=%d,ratio=%s", size, shorthandRatio)
		}
	}
	c.Warm.Pools, err = ParsePools(spec, c.Region)
	return err
}

// shorthandRatio is the share of live sessions OPENBASE_WARM_POOL_SIZE keeps
// ready beyond its size (and at least the claims of the last minute).
const shorthandRatio = "0.25"

// ParsePools reads "name:key=value,...;name2:..." pool specs. Keys: size,
// min, max, headless, viewport (WxH), runtimeClass, maxAge, ratio, region.
// A pool whose region differs from the installation's is ignored.
func ParsePools(spec, region string) ([]WarmPool, error) {
	var out []WarmPool
	seen := map[string]bool{}
	for _, part := range strings.Split(spec, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, opts, _ := strings.Cut(part, ":")
		name = strings.TrimSpace(name)
		if !poolName(name) || seen[name] {
			return nil, fmt.Errorf("OPENBASE_WARM_POOLS: invalid or repeated pool name %q", name)
		}
		seen[name] = true
		p := WarmPool{Name: name, Size: 1, Min: -1, Max: -1, Viewport: contract.DefaultViewport, MaxAge: 30 * time.Minute}
		keep := true
		for _, kv := range strings.Split(opts, ",") {
			kv = strings.TrimSpace(kv)
			if kv == "" {
				continue
			}
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return nil, fmt.Errorf("OPENBASE_WARM_POOLS %s: expected key=value, got %q", name, kv)
			}
			var err error
			switch k {
			case "size":
				p.Size, err = strconv.Atoi(v)
			case "min":
				p.Min, err = strconv.Atoi(v)
			case "max":
				p.Max, err = strconv.Atoi(v)
			case "headless":
				p.Headless, err = strconv.ParseBool(v)
			case "viewport":
				w, h, _ := strings.Cut(v, "x")
				if p.Viewport.Width, err = strconv.Atoi(w); err == nil {
					p.Viewport.Height, err = strconv.Atoi(h)
				}
				if err == nil && (p.Viewport.Width < 100 || p.Viewport.Width > 7680 || p.Viewport.Height < 100 || p.Viewport.Height > 4320) {
					err = errors.New("viewport out of range")
				}
			case "runtimeClass":
				p.RuntimeClass = v
			case "maxAge":
				p.MaxAge, err = time.ParseDuration(v)
				if err == nil && p.MaxAge < time.Minute {
					err = errors.New("maxAge below 1m")
				}
			case "ratio":
				p.Ratio, err = strconv.ParseFloat(v, 64)
				if err == nil && (p.Ratio < 0 || p.Ratio > 10) {
					err = errors.New("ratio out of range")
				}
			case "region":
				keep = v == region
			default:
				err = errors.New("unknown key")
			}
			if err != nil {
				return nil, fmt.Errorf("OPENBASE_WARM_POOLS %s: %s: %w", name, k, err)
			}
		}
		if p.Min < 0 {
			p.Min = p.Size
		}
		if p.Max < 0 {
			p.Max = max(p.Size, p.Min)
			if p.Ratio > 0 {
				p.Max = max(p.Max, 4*p.Size, 4)
			}
		}
		if p.Size < 0 || p.Min < 0 || p.Max > 500 || p.Min > p.Max || p.Size > p.Max {
			return nil, fmt.Errorf("OPENBASE_WARM_POOLS %s: need 0 <= min <= size <= max <= 500", name)
		}
		if keep {
			out = append(out, p)
		}
	}
	return out, nil
}

func poolName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}
