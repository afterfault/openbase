// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// RuntimeModal runs sessions on Modal (docs/runtimes/modal.md).
const RuntimeModal = "modal"

// Modal configures the Modal runtime driver (OPENBASE_MODAL_*). The Modal
// token comes from MODAL_TOKEN_ID and MODAL_TOKEN_SECRET (or the Modal CLI's
// config file), never from an OPENBASE_ setting.
type Modal struct {
	// Environment (empty: the token's default) and App hold every sandbox;
	// Installation tags them, so a sweep never touches another
	// installation's sandboxes. The app name should start with "openbase-".
	Environment, App, Installation string
	// Image is a published Modal image name (openbase modal image prints
	// it) or an image ID (im-...).
	Image string
	// MaxLifetime is each sandbox's hard Modal timeout; IdleTimeout ends a
	// sandbox nobody has used for that long.
	MaxLifetime, IdleTimeout time.Duration
	// InboundCIDRs are the control plane's egress addresses: the only
	// sources that may open a session's agent tunnel.
	InboundCIDRs []string
	// InboundAllowBroad accepts inbound prefixes wider than /16 (IPv4) or
	// /48 (IPv6), which New otherwise refuses.
	InboundAllowBroad bool
	// EgressCIDRs narrows the default outbound allowlist (every public IPv4
	// range); BlockEgress allows sandboxes to reach only the control plane.
	EgressCIDRs []string
	BlockEgress bool
	// Snapshots turns on memory snapshots and the experimental
	// checkpoint and fork API.
	Snapshots bool
}

// BroadCIDRs returns the prefixes wider than an IPv4 /16 or an IPv6 /48:
// an inbound allowlist that size is not "the control plane's addresses".
func BroadCIDRs(cidrs []string) []string {
	var out []string
	for _, c := range cidrs {
		p, err := netip.ParsePrefix(strings.TrimSpace(c))
		if err != nil {
			continue
		}
		if (p.Addr().Is4() && p.Bits() < 16) || (!p.Addr().Is4() && p.Bits() < 48) {
			out = append(out, p.String())
		}
	}
	return out
}

func modalSettings(c *Config) error {
	m := Modal{
		Environment: setting("MODAL_ENVIRONMENT", ""), App: setting("MODAL_APP", "openbase-sessions"),
		Installation: setting("MODAL_INSTALLATION", "openbase"), Image: setting("MODAL_IMAGE", ""),
	}
	if m.Image == "" {
		return errors.New("OPENBASE_MODAL_IMAGE is required with the modal runtime (run openbase modal image)")
	}
	var err error
	// Modal takes whole seconds only; anything else would pass here and
	// fail every create.
	if m.MaxLifetime, err = time.ParseDuration(setting("MODAL_MAX_LIFETIME", "6h")); err != nil || m.MaxLifetime < time.Minute || m.MaxLifetime > 24*time.Hour || m.MaxLifetime%time.Second != 0 {
		return errors.New("OPENBASE_MODAL_MAX_LIFETIME must be a whole number of seconds from 1m to 24h")
	}
	if m.IdleTimeout, err = time.ParseDuration(setting("MODAL_IDLE_TIMEOUT", "15m")); err != nil || m.IdleTimeout < 10*time.Second || m.IdleTimeout > m.MaxLifetime || m.IdleTimeout%time.Second != 0 {
		return errors.New("OPENBASE_MODAL_IDLE_TIMEOUT must be a whole number of seconds from 10s to OPENBASE_MODAL_MAX_LIFETIME")
	}
	if m.InboundCIDRs, err = ParseCIDRs(setting("MODAL_INBOUND_CIDRS", "")); err != nil {
		return fmt.Errorf("OPENBASE_MODAL_INBOUND_CIDRS: %w", err)
	}
	if len(m.InboundCIDRs) == 0 {
		return errors.New("OPENBASE_MODAL_INBOUND_CIDRS is required: the control plane's egress addresses, the only sources allowed to open a session tunnel")
	}
	broad, err := strconv.ParseBool(setting("MODAL_INBOUND_ALLOW_BROAD", "false"))
	if err != nil {
		return errors.New("OPENBASE_MODAL_INBOUND_ALLOW_BROAD must be true or false")
	}
	if !broad {
		if wide := BroadCIDRs(m.InboundCIDRs); len(wide) > 0 {
			return fmt.Errorf("OPENBASE_MODAL_INBOUND_CIDRS: %s would let much of the internet open session tunnels, leaving only the agent token in the way; list the control plane's egress addresses, or set OPENBASE_MODAL_INBOUND_ALLOW_BROAD=true to accept it", strings.Join(wide, ", "))
		}
	}
	m.InboundAllowBroad = broad
	switch v := strings.TrimSpace(setting("MODAL_EGRESS", "public")); v {
	case "public":
	case "none":
		m.BlockEgress = true
	default:
		if m.EgressCIDRs, err = ParseCIDRs(v); err != nil {
			return fmt.Errorf("OPENBASE_MODAL_EGRESS must be public, none or a CIDR list: %w", err)
		}
	}
	if m.Snapshots, err = strconv.ParseBool(setting("MODAL_SNAPSHOTS", "false")); err != nil {
		return errors.New("OPENBASE_MODAL_SNAPSHOTS must be true or false")
	}
	if c.InternalURL == "" || !strings.HasPrefix(c.InternalURL, "https://") {
		return errors.New("OPENBASE_INTERNAL_URL must be an https URL Modal sandboxes can reach with the modal runtime")
	}
	if c.InternalListenAddr == "" {
		c.InternalListenAddr = "127.0.0.1:8081"
	}
	c.Modal = m
	return nil
}
