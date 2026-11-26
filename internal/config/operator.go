// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"os"
)

// Operator configures cmd/openbase-operator (OPENBASE_OPERATOR_*).
type Operator struct {
	// MetricsAddr serves controller metrics; "0" disables them.
	MetricsAddr string
	// ProbeAddr serves /healthz and /readyz.
	ProbeAddr   string
	LeaderElect bool
	// WatchNamespace limits the operator to OpenBase resources in one
	// namespace. Empty watches all namespaces.
	WatchNamespace string
	// Namespace is where the operator runs (OPENBASE_OPERATOR_NAMESPACE,
	// from the downward API); no installation may put sessions there.
	Namespace string
	// SeccompProfile is the Chromium seccomp profile installed on nodes;
	// OPENBASE_SECCOMP_PROFILE, which the server image sets.
	SeccompProfile []byte
}

// LoadOperator reads the operator settings.
func LoadOperator() (Operator, error) {
	o := Operator{
		MetricsAddr:    setting("OPERATOR_METRICS_ADDR", ":8090"),
		ProbeAddr:      setting("OPERATOR_PROBE_ADDR", ":8091"),
		WatchNamespace: setting("OPERATOR_WATCH_NAMESPACE", ""),
		Namespace:      setting("OPERATOR_NAMESPACE", "openbase-system"),
	}
	switch setting("OPERATOR_LEADER_ELECT", "on") {
	case "on":
		o.LeaderElect = true
	case "off":
	default:
		return Operator{}, errors.New("OPENBASE_OPERATOR_LEADER_ELECT must be on or off")
	}
	path := setting("SECCOMP_PROFILE", "/etc/openbase/seccomp-chromium.json")
	b, err := os.ReadFile(path) // #nosec G304 -- operator-configured path
	if err != nil {
		return Operator{}, errors.New("OPENBASE_SECCOMP_PROFILE: " + err.Error())
	}
	if len(b) == 0 {
		return Operator{}, errors.New("OPENBASE_SECCOMP_PROFILE is empty")
	}
	o.SeccompProfile = b
	return o, nil
}
