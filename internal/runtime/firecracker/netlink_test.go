// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"encoding/binary"
	"testing"

	"golang.org/x/sys/unix"
)

func TestParseLinkMsgOperAndBridgePortState(t *testing.T) {
	var payload nlBuf
	payload.putIfInfo(42, unix.IFF_UP|unix.IFF_LOWER_UP, 0)
	payload.putAttrU8(unix.IFLA_OPERSTATE, ifOperUp)
	li := payload.startNested(unix.IFLA_LINKINFO)
	payload.putAttrString(unix.IFLA_INFO_SLAVE_KIND, "bridge")
	sd := payload.startNested(unix.IFLA_INFO_SLAVE_DATA)
	payload.putAttrU8(iflaBrportState, brStateForwarding)
	payload.endNested(sd)
	payload.endNested(li)

	total := unix.NLMSG_HDRLEN + len(payload.bytes())
	msg := make([]byte, total)
	binary.LittleEndian.PutUint32(msg[0:4], uint32(total))
	binary.LittleEndian.PutUint16(msg[4:6], unix.RTM_NEWLINK)
	copy(msg[unix.NLMSG_HDRLEN:], payload.bytes())

	idx, st, ok := parseLinkMsg(msg)
	if !ok {
		t.Fatal("parseLinkMsg returned ok=false")
	}
	if idx != 42 {
		t.Fatalf("ifindex = %d, want 42", idx)
	}
	if st.flags != unix.IFF_UP|unix.IFF_LOWER_UP {
		t.Fatalf("flags = 0x%x, want 0x%x", st.flags, unix.IFF_UP|unix.IFF_LOWER_UP)
	}
	if st.oper != ifOperUp {
		t.Fatalf("oper = %d, want %d", st.oper, ifOperUp)
	}
	if !st.hasBrPort || st.brPortState != brStateForwarding {
		t.Fatalf("brPort = (%v, %d), want (true, %d)", st.hasBrPort, st.brPortState, brStateForwarding)
	}
}
