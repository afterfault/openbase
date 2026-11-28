// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"errors"
	"net/url"
)

func checkEndpoint(raw string, allowHTTP bool) error {
	if len(raw) > 2048 {
		return errors.New("endpoint must be at most 2048 characters")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("endpoint must be an absolute URL without credentials")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && allowHTTP:
	default:
		return errors.New("endpoint must use https")
	}
	return nil
}
