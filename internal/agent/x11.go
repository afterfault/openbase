// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// setWorkArea tells X clients on display :n that a desktop panel reserves
// the bottom taskbar pixels of a width x height screen, the way a desktop's
// window manager does: it sets the root window's _NET_WORKAREA (EWMH),
// which Chromium reports as screen.availWidth and availHeight. Xvfb alone
// has no window manager, so the work area would equal the screen, which no
// desktop with a panel shows. It speaks just enough of the X11 protocol
// (connection setup, InternAtom, ChangeProperty) over the display's Unix
// socket; Xvfb accepts local clients without authorization.
func setWorkArea(ctx context.Context, n, width, height, taskbar int) error {
	d := net.Dialer{Timeout: 2 * time.Second}
	c, err := d.DialContext(ctx, "unix", fmt.Sprintf("/tmp/.X11-unix/X%d", n))
	if err != nil {
		return err
	}
	defer c.Close() //nolint:errcheck // short-lived
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(c)
	le := binary.LittleEndian
	// Connection setup: little-endian, protocol 11.0, no authorization.
	if _, err := c.Write([]byte{'l', 0, 11, 0, 0, 0, 0, 0, 0, 0, 0, 0}); err != nil {
		return err
	}
	head := make([]byte, 8)
	if _, err := io.ReadFull(r, head); err != nil {
		return err
	}
	if head[0] != 1 {
		return errors.New("the X server refused the connection")
	}
	body := make([]byte, int(le.Uint16(head[6:]))*4)
	if _, err := io.ReadFull(r, body); err != nil {
		return err
	}
	if len(body) < 32 {
		return errors.New("short X setup reply")
	}
	vendor := int(le.Uint16(body[16:]))
	formats := int(body[21])
	at := 32 + (vendor+3)/4*4 + formats*8
	if len(body) < at+4 {
		return errors.New("the X setup reply has no screen")
	}
	root := le.Uint32(body[at:])
	atom := func(name string) (uint32, error) {
		pad := (4 - len(name)%4) % 4
		req := make([]byte, 8, 8+len(name)+pad)
		req[0] = 16                                        // InternAtom, only-if-exists false
		le.PutUint16(req[2:], uint16((8+len(name)+pad)/4)) // #nosec G115 -- fixed short names
		le.PutUint16(req[4:], uint16(len(name)))           // #nosec G115 -- fixed short names
		req = append(append(req, name...), make([]byte, pad)...)
		if _, err := c.Write(req); err != nil {
			return 0, err
		}
		reply := make([]byte, 32)
		if _, err := io.ReadFull(r, reply); err != nil {
			return 0, err
		}
		if reply[0] != 1 {
			return 0, errors.New("the X server refused InternAtom")
		}
		return le.Uint32(reply[8:]), nil
	}
	set := func(prop string, values ...uint32) error {
		a, err := atom(prop)
		if err != nil {
			return err
		}
		const cardinal = 6
		req := make([]byte, 24, 24+4*len(values))
		req[0], req[1] = 18, 0                       // ChangeProperty, mode Replace
		le.PutUint16(req[2:], uint16(6+len(values))) // #nosec G115 -- a handful of values
		le.PutUint32(req[4:], root)
		le.PutUint32(req[8:], a)
		le.PutUint32(req[12:], cardinal)
		req[16] = 32
		le.PutUint32(req[20:], uint32(len(values))) // #nosec G115 -- a handful of values
		for _, v := range values {
			req = le.AppendUint32(req, v)
		}
		_, err = c.Write(req)
		return err
	}
	if err := set("_NET_NUMBER_OF_DESKTOPS", 1); err != nil {
		return err
	}
	if err := set("_NET_CURRENT_DESKTOP", 0); err != nil {
		return err
	}
	// #nosec G115 -- display sizes are bounded by the session's viewport limits.
	if err := set("_NET_WORKAREA", 0, 0, uint32(width), uint32(height-taskbar)); err != nil {
		return err
	}
	// GetInputFocus is answered only after the requests before it were
	// processed, so a reply means the properties are set.
	if _, err := c.Write([]byte{43, 0, 1, 0}); err != nil {
		return err
	}
	for {
		reply := make([]byte, 32)
		if _, err := io.ReadFull(r, reply); err != nil {
			return err
		}
		switch reply[0] {
		case 0:
			return fmt.Errorf("the X server returned error %d", reply[1])
		case 1:
			return nil
		}
	}
}
