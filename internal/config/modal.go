package config

import (
	"errors"
	"fmt"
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
	// EgressCIDRs narrows the default outbound allowlist (every public IPv4
	// range); BlockEgress allows sandboxes to reach only the control plane.
	EgressCIDRs []string
	BlockEgress bool
	// Snapshots turns on memory snapshots and the experimental
	// checkpoint and fork API.
	Snapshots bool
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
	if m.MaxLifetime, err = time.ParseDuration(setting("MODAL_MAX_LIFETIME", "6h")); err != nil || m.MaxLifetime < time.Minute || m.MaxLifetime > 24*time.Hour {
		return errors.New("OPENBASE_MODAL_MAX_LIFETIME must be a duration from 1m to 24h")
	}
	if m.IdleTimeout, err = time.ParseDuration(setting("MODAL_IDLE_TIMEOUT", "15m")); err != nil || m.IdleTimeout < 10*time.Second || m.IdleTimeout > m.MaxLifetime {
		return errors.New("OPENBASE_MODAL_IDLE_TIMEOUT must be a duration from 10s to OPENBASE_MODAL_MAX_LIFETIME")
	}
	if m.InboundCIDRs, err = ParseCIDRs(setting("MODAL_INBOUND_CIDRS", "")); err != nil {
		return fmt.Errorf("OPENBASE_MODAL_INBOUND_CIDRS: %w", err)
	}
	if len(m.InboundCIDRs) == 0 {
		return errors.New("OPENBASE_MODAL_INBOUND_CIDRS is required: the control plane's egress addresses, the only sources allowed to open a session tunnel")
	}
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
