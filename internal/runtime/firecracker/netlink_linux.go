// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	iflaBrportState    = 1
	iflaBrportIsolated = 33
	brStateForwarding  = 3
	ifOperUp           = 6
	nlaTypeMask        = 0x3fff
	nlaFNested         = 0x8000
	nlSeqInit          = 1
)

var nlSeq atomic.Uint32

// createTap creates a persistent tap device named name via /dev/net/tun.
//
// No process may start while the descriptor is open: a child inherits it, and
// the kernel can wake the parent before it closes the child's close-on-exec
// descriptors. On a busy host that child held the tap long enough for the
// Firecracker it was made for to be refused with "Resource busy".
func createTap(name string) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open /dev/net/tun: %w", err)
	}
	defer unix.Close(fd) //nolint:errcheck // tun device fd
	var ifr struct {
		name  [unix.IFNAMSIZ]byte
		flags uint16
		_     [22]byte
	}
	copy(ifr.name[:], name)
	ifr.flags = unix.IFF_TAP | unix.IFF_NO_PI | unix.IFF_VNET_HDR
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.TUNSETIFF), uintptr(unsafe.Pointer(&ifr))); e != 0 { //nolint:gosec // TUNSETIFF takes a pointer to struct ifreq
		return fmt.Errorf("TUNSETIFF %s: %w", name, e)
	}
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.TUNSETPERSIST), 1); e != 0 {
		return fmt.Errorf("TUNSETPERSIST %s: %w", name, e)
	}
	return nil
}

// ifIndex returns the kernel interface index for name via SIOCGIFINDEX.
func ifIndex(name string) (int32, error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd) //nolint:errcheck // ioctl socket
	var ifr struct {
		name  [unix.IFNAMSIZ]byte
		index int32
		_     [20]byte
	}
	copy(ifr.name[:], name)
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.SIOCGIFINDEX), uintptr(unsafe.Pointer(&ifr))); e != 0 { //nolint:gosec // SIOCGIFINDEX takes a pointer to struct ifreq
		return 0, e
	}
	return ifr.index, nil
}

// BridgeMAC returns the bridge's Ethernet MAC address when it is explicitly
// pinned (addr_assign_type == 3, NET_ADDR_SET) and valid unicast. Unpinned
// Linux bridges change MAC on every tap attach/delete, which would stale a
// static guest ARP entry.
func BridgeMAC(bridge string) (string, error) {
	if err := checkBridge(bridge); err != nil {
		return "", err
	}
	if assign, err := os.ReadFile("/sys/class/net/" + bridge + "/addr_assign_type"); err == nil && strings.TrimSpace(string(assign)) != "3" { // #nosec G304 -- validated bridge interface name
		return "", nil
	}
	b, err := os.ReadFile("/sys/class/net/" + bridge + "/address") // #nosec G304 -- validated bridge interface name
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	hw, err := net.ParseMAC(s)
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 || (hw[0]|hw[1]|hw[2]|hw[3]|hw[4]|hw[5]) == 0 {
		return "", nil
	}
	return s, nil
}

// deleteLink deletes the network interface named name via netlink, ignoring ENODEV.
func deleteLink(name string) error {
	idx, err := ifIndex(name)
	if errors.Is(err, unix.ENODEV) {
		return nil
	}
	if err != nil {
		return err
	}
	var b nlBuf
	b.putIfInfo(idx, 0, 0)
	err = nlCall(unix.RTM_DELLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK, b.bytes())
	if errors.Is(err, unix.ENODEV) {
		return nil
	}
	return err
}

// AttachTap enslaves tap to bridge, optionally marks it as an isolated bridge
// port, brings it up via netlink (no subprocesses), and waits until both the
// bridge port and bridge reach forwarding/LOWER_UP state so the first packet
// after AttachTap is not dropped while linkwatch finishes asynchronously.
func AttachTap(tap, bridge string, isolated bool) error {
	tapIdx, err := ifIndex(tap)
	if err != nil {
		return fmt.Errorf("tap %s: %w", tap, err)
	}
	brIdx, err := ifIndex(bridge)
	if err != nil {
		return fmt.Errorf("bridge %s: %w", bridge, err)
	}
	fd, err := openNetlink()
	if err != nil {
		return err
	}
	defer unix.Close(fd) //nolint:errcheck // netlink socket

	// Subscribe to RTMGRP_LINK before changing link state so we never miss the
	// linkwatch notification transitioning tap/bridge to LOWER_UP + FORWARDING.
	evfd, err := openNetlinkGroup(unix.RTMGRP_LINK)
	if err != nil {
		return err
	}
	defer unix.Close(evfd) //nolint:errcheck // netlink event socket

	if isolated {
		// Attach while down, mark isolated while still down, then bring up so
		// the tap is never forwarding on the bridge without port isolation.
		var b nlBuf
		b.putIfInfo(tapIdx, 0, 0)
		b.putAttrU32(unix.IFLA_MASTER, uint32(brIdx)) //nolint:gosec // kernel ifindex is positive
		if err := nlCallFD(fd, unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK, b.bytes()); err != nil {
			return fmt.Errorf("attach %s to %s: %w", tap, bridge, err)
		}
		var iso nlBuf
		iso.putIfInfo(tapIdx, 0, 0)
		linkInfo := iso.startNested(unix.IFLA_LINKINFO)
		iso.putAttrString(unix.IFLA_INFO_SLAVE_KIND, "bridge")
		slaveData := iso.startNested(unix.IFLA_INFO_SLAVE_DATA)
		iso.putAttrU8(iflaBrportIsolated, 1)
		iso.endNested(slaveData)
		iso.endNested(linkInfo)
		if err := nlCallFD(fd, unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK, iso.bytes()); err != nil {
			return fmt.Errorf("isolate %s: %w", tap, err)
		}
		var up nlBuf
		up.putIfInfo(tapIdx, unix.IFF_UP, unix.IFF_UP)
		if err := nlCallFD(fd, unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK, up.bytes()); err != nil {
			return fmt.Errorf("bring up %s: %w", tap, err)
		}
	} else {
		var b nlBuf
		b.putIfInfo(tapIdx, unix.IFF_UP, unix.IFF_UP)
		b.putAttrU32(unix.IFLA_MASTER, uint32(brIdx)) //nolint:gosec // kernel ifindex is positive
		if err := nlCallFD(fd, unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK, b.bytes()); err != nil {
			return fmt.Errorf("attach %s to %s: %w", tap, bridge, err)
		}
	}
	waitLinkForwarding(fd, evfd, tapIdx, brIdx, 500*time.Millisecond)
	return nil
}

// DetachTap removes tap from its bridge and leaves it down (or keeps it up if
// keepUp is true) so it can be reused without re-creating the device.
func DetachTap(tap string, keepUp bool) error {
	tapIdx, err := ifIndex(tap)
	if errors.Is(err, unix.ENODEV) {
		return nil
	}
	if err != nil {
		return err
	}
	var flags, change uint32
	if !keepUp {
		change = unix.IFF_UP
	}
	var b nlBuf
	b.putIfInfo(tapIdx, flags, change)
	b.putAttrU32(unix.IFLA_MASTER, 0)
	return nlCall(unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK, b.bytes())
}

// PrimeNeighbor installs the host's ARP neighbor entry (bridge -> ip/mac) and
// bridge FDB entry (tap -> mac) so the first TCP SYN to the clone reaches it
// without ARP resolution or stale-neighbor retries.
func PrimeNeighbor(bridge, tap string, ip netip.Addr, mac net.HardwareAddr) error {
	if !ip.Is4() || len(mac) != 6 {
		return errors.New("firecracker: invalid IPv4 or MAC for neighbor")
	}
	brIdx, err := ifIndex(bridge)
	if err != nil {
		return err
	}
	tapIdx, err := ifIndex(tap)
	if err != nil {
		return err
	}
	fd, err := openNetlink()
	if err != nil {
		return err
	}
	defer unix.Close(fd) //nolint:errcheck // netlink socket

	ip4 := ip.As4()
	var arp nlBuf
	arp.putNdMsg(unix.AF_INET, brIdx, unix.NUD_REACHABLE, 0)
	arp.putAttr(unix.NDA_DST, ip4[:])
	arp.putAttr(unix.NDA_LLADDR, mac)
	if err := nlCallFD(fd, unix.RTM_NEWNEIGH, unix.NLM_F_REQUEST|unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_REPLACE, arp.bytes()); err != nil {
		return fmt.Errorf("neigh %s: %w", ip, err)
	}
	var fdb nlBuf
	fdb.putNdMsg(unix.AF_BRIDGE, tapIdx, unix.NUD_NOARP, unix.NTF_MASTER)
	fdb.putAttr(unix.NDA_LLADDR, mac)
	if err := nlCallFD(fd, unix.RTM_NEWNEIGH, unix.NLM_F_REQUEST|unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_REPLACE, fdb.bytes()); err != nil {
		return fmt.Errorf("fdb %s: %w", mac, err)
	}
	return nil
}

// ClearNeighbor removes a clone's ARP entry from bridge on teardown so a later
// reuse of the slot never sees a stale neighbor state.
func ClearNeighbor(bridge string, ip netip.Addr) {
	if !ip.Is4() {
		return
	}
	brIdx, err := ifIndex(bridge)
	if err != nil {
		return
	}
	ip4 := ip.As4()
	var arp nlBuf
	arp.putNdMsg(unix.AF_INET, brIdx, 0, 0)
	arp.putAttr(unix.NDA_DST, ip4[:])
	_ = nlCall(unix.RTM_DELNEIGH, unix.NLM_F_REQUEST|unix.NLM_F_ACK, arp.bytes())
}

func openNetlink() (int, error) {
	return openNetlinkGroup(0)
}

func openNetlinkGroup(groups uint32) (int, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return -1, err
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: groups}); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

type linkState struct {
	flags       uint32
	oper        uint8
	brPortState uint8
	hasBrPort   bool
}

func parseLinkMsg(msg []byte) (idx int32, st linkState, ok bool) {
	if len(msg) < unix.NLMSG_HDRLEN+16 {
		return 0, st, false
	}
	idx = int32(binary.LittleEndian.Uint32(msg[unix.NLMSG_HDRLEN+4 : unix.NLMSG_HDRLEN+8])) //nolint:gosec // kernel ifindex
	st.flags = binary.LittleEndian.Uint32(msg[unix.NLMSG_HDRLEN+8 : unix.NLMSG_HDRLEN+12])
	off := unix.NLMSG_HDRLEN + 16
	for off+4 <= len(msg) {
		alen := int(binary.LittleEndian.Uint16(msg[off : off+2]))
		atype := binary.LittleEndian.Uint16(msg[off+2:off+4]) & nlaTypeMask
		if alen < 4 || off+alen > len(msg) {
			break
		}
		val := msg[off+4 : off+alen]
		switch atype {
		case unix.IFLA_OPERSTATE:
			if len(val) >= 1 {
				st.oper = val[0]
			}
		case unix.IFLA_LINKINFO:
			parseLinkInfoSlave(val, &st)
		}
		off += (alen + 3) &^ 3
	}
	return idx, st, true
}

func parseLinkInfoSlave(attrs []byte, st *linkState) {
	off := 0
	for off+4 <= len(attrs) {
		alen := int(binary.LittleEndian.Uint16(attrs[off : off+2]))
		atype := binary.LittleEndian.Uint16(attrs[off+2:off+4]) & nlaTypeMask
		if alen < 4 || off+alen > len(attrs) {
			break
		}
		if atype == unix.IFLA_INFO_SLAVE_DATA {
			sd := attrs[off+4 : off+alen]
			so := 0
			for so+4 <= len(sd) {
				slen := int(binary.LittleEndian.Uint16(sd[so : so+2]))
				stype := binary.LittleEndian.Uint16(sd[so+2:so+4]) & nlaTypeMask
				if slen < 4 || so+slen > len(sd) {
					break
				}
				if stype == iflaBrportState && slen >= 5 {
					st.brPortState = sd[so+4]
					st.hasBrPort = true
				}
				so += (slen + 3) &^ 3
			}
		}
		off += (alen + 3) &^ 3
	}
}

func getLinkState(fd int, idx int32) (linkState, error) {
	var b nlBuf
	b.putIfInfo(idx, 0, 0)
	seq := nlSeq.Add(1) + nlSeqInit
	total := unix.NLMSG_HDRLEN + len(b.bytes())
	msg := make([]byte, total)
	binary.LittleEndian.PutUint32(msg[0:4], uint32(total)) //nolint:gosec // small netlink message
	binary.LittleEndian.PutUint16(msg[4:6], unix.RTM_GETLINK)
	binary.LittleEndian.PutUint16(msg[6:8], unix.NLM_F_REQUEST)
	binary.LittleEndian.PutUint32(msg[8:12], seq)
	copy(msg[unix.NLMSG_HDRLEN:], b.bytes())
	if err := unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return linkState{}, err
	}
	var resp [8192]byte
	for {
		n, _, err := unix.Recvfrom(fd, resp[:], 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return linkState{}, err
		}
		if n < unix.NLMSG_HDRLEN {
			return linkState{}, errors.New("short netlink reply")
		}
		if binary.LittleEndian.Uint32(resp[8:12]) != seq {
			continue
		}
		if binary.LittleEndian.Uint16(resp[4:6]) == unix.NLMSG_ERROR {
			if n < unix.NLMSG_HDRLEN+4 {
				return linkState{}, errors.New("short netlink error")
			}
			code := int32(binary.LittleEndian.Uint32(resp[unix.NLMSG_HDRLEN : unix.NLMSG_HDRLEN+4])) //nolint:gosec // signed errno from kernel
			if code < 0 {
				return linkState{}, unix.Errno(uint32(-int64(code))) //nolint:gosec // kernel netlink negative errno fits in uint32
			}
			return linkState{}, unix.Errno(uint32(code))
		}
		_, st, ok := parseLinkMsg(resp[:n])
		if !ok {
			return linkState{}, errors.New("short link reply")
		}
		return st, nil
	}
}

// waitLinkForwarding waits until tap is LOWER_UP, IF_OPER_UP and in
// BR_STATE_FORWARDING on bridge, and bridge itself is LOWER_UP and IF_OPER_UP.
// Linux brings a previously-DOWN tap to IF_OPER_UP asynchronously on the
// linkwatch workqueue, so returning earlier lets the host's first TCP SYN get
// dropped in br_dev_xmit and stall for the 1 s initial TCP SYN RTO.
func waitLinkForwarding(qfd, evfd int, tapIdx, brIdx int32, timeout time.Duration) {
	tapSt, err := getLinkState(qfd, tapIdx)
	if err != nil {
		return
	}
	brSt, err := getLinkState(qfd, brIdx)
	if err != nil {
		return
	}
	ready := func() bool {
		tapOK := (tapSt.flags&unix.IFF_LOWER_UP != 0) && tapSt.oper == ifOperUp &&
			(!tapSt.hasBrPort || tapSt.brPortState == brStateForwarding)
		brOK := (brSt.flags&unix.IFF_LOWER_UP != 0) && brSt.oper == ifOperUp
		return tapOK && brOK
	}
	if ready() {
		return
	}
	deadline := time.Now().Add(timeout)
	var buf [8192]byte
	for !ready() {
		rem := time.Until(deadline)
		if rem <= 0 {
			return
		}
		waitMs := int(min(rem, 25*time.Millisecond).Milliseconds())
		if waitMs <= 0 {
			waitMs = 1
		}
		pfd := []unix.PollFd{{Fd: int32(evfd), Events: unix.POLLIN}} //nolint:gosec // valid socket fd
		n, err := unix.Poll(pfd, waitMs)
		if err != nil && !errors.Is(err, unix.EINTR) {
			return
		}
		if n <= 0 {
			if st, qerr := getLinkState(qfd, tapIdx); qerr == nil {
				tapSt = st
			}
			if st, qerr := getLinkState(qfd, brIdx); qerr == nil {
				brSt = st
			}
			continue
		}
		rlen, _, err := unix.Recvfrom(evfd, buf[:], 0)
		if err != nil {
			if errors.Is(err, unix.ENOBUFS) {
				if st, qerr := getLinkState(qfd, tapIdx); qerr == nil {
					tapSt = st
				}
				if st, qerr := getLinkState(qfd, brIdx); qerr == nil {
					brSt = st
				}
			}
			continue
		}
		off := 0
		var refreshTap, refreshBr bool
		for off+unix.NLMSG_HDRLEN <= rlen {
			mlen := int(binary.LittleEndian.Uint32(buf[off : off+4]))
			mtype := binary.LittleEndian.Uint16(buf[off+4 : off+6])
			if mlen < unix.NLMSG_HDRLEN || off+mlen > rlen {
				break
			}
			if mtype == unix.RTM_NEWLINK && mlen >= unix.NLMSG_HDRLEN+8 {
				idx := int32(binary.LittleEndian.Uint32(buf[off+unix.NLMSG_HDRLEN+4 : off+unix.NLMSG_HDRLEN+8])) //nolint:gosec // kernel ifindex
				switch idx {
				case tapIdx:
					refreshTap = true
				case brIdx:
					refreshBr = true
				}
			}
			off += (mlen + 3) &^ 3
		}
		// Re-query canonical state via RTM_GETLINK rather than applying the
		// broadcast payload directly: AF_BRIDGE RTM_NEWLINK events omit
		// IFLA_OPERSTATE, which would otherwise clobber oper back to 0.
		if refreshTap {
			if st, qerr := getLinkState(qfd, tapIdx); qerr == nil {
				tapSt = st
			}
		}
		if refreshBr {
			if st, qerr := getLinkState(qfd, brIdx); qerr == nil {
				brSt = st
			}
		}
	}
}

func nlCall(msgType, flags uint16, payload []byte) error {
	fd, err := openNetlink()
	if err != nil {
		return err
	}
	defer unix.Close(fd) //nolint:errcheck // netlink socket
	return nlCallFD(fd, msgType, flags, payload)
}

func nlCallFD(fd int, msgType, flags uint16, payload []byte) error {
	seq := nlSeq.Add(1) + nlSeqInit
	total := unix.NLMSG_HDRLEN + len(payload)
	msg := make([]byte, total)
	binary.LittleEndian.PutUint32(msg[0:4], uint32(total)) //nolint:gosec // small netlink message
	binary.LittleEndian.PutUint16(msg[4:6], msgType)
	binary.LittleEndian.PutUint16(msg[6:8], flags)
	binary.LittleEndian.PutUint32(msg[8:12], seq)
	copy(msg[unix.NLMSG_HDRLEN:], payload)
	if err := unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	var resp [4096]byte
	for {
		n, _, err := unix.Recvfrom(fd, resp[:], 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n < unix.NLMSG_HDRLEN {
			return errors.New("short netlink reply")
		}
		rtype := binary.LittleEndian.Uint16(resp[4:6])
		rseq := binary.LittleEndian.Uint32(resp[8:12])
		if rseq != seq {
			continue
		}
		if rtype == unix.NLMSG_ERROR {
			if n < unix.NLMSG_HDRLEN+4 {
				return errors.New("short netlink error")
			}
			code := int32(binary.LittleEndian.Uint32(resp[unix.NLMSG_HDRLEN : unix.NLMSG_HDRLEN+4])) //nolint:gosec // signed errno from kernel
			if code == 0 {
				return nil
			}
			if code < 0 {
				return unix.Errno(uint32(-int64(code))) //nolint:gosec // kernel netlink negative errno fits in uint32
			}
			return unix.Errno(uint32(code))
		}
		return nil
	}
}

type nlBuf struct{ b []byte }

func (n *nlBuf) bytes() []byte { return n.b }

func (n *nlBuf) putIfInfo(index int32, flags, change uint32) {
	var h [16]byte
	h[0] = unix.AF_UNSPEC
	binary.LittleEndian.PutUint32(h[4:8], uint32(index)) //nolint:gosec // positive ifindex
	binary.LittleEndian.PutUint32(h[8:12], flags)
	binary.LittleEndian.PutUint32(h[12:16], change)
	n.b = append(n.b, h[:]...)
}

func (n *nlBuf) putNdMsg(family uint8, index int32, state uint16, flags uint8) {
	var h [12]byte
	h[0] = family
	binary.LittleEndian.PutUint32(h[4:8], uint32(index)) //nolint:gosec // positive ifindex
	binary.LittleEndian.PutUint16(h[8:10], state)
	h[10] = flags
	n.b = append(n.b, h[:]...)
}

func (n *nlBuf) putAttr(typ uint16, data []byte) {
	l := 4 + len(data)
	pad := (4 - (l & 3)) & 3
	var hdr [4]byte
	binary.LittleEndian.PutUint16(hdr[0:2], uint16(l)) //nolint:gosec // small attr
	binary.LittleEndian.PutUint16(hdr[2:4], typ)
	n.b = append(n.b, hdr[:]...)
	n.b = append(n.b, data...)
	for range pad {
		n.b = append(n.b, 0)
	}
}

func (n *nlBuf) putAttrU32(typ uint16, v uint32) {
	var d [4]byte
	binary.LittleEndian.PutUint32(d[:], v)
	n.putAttr(typ, d[:])
}

func (n *nlBuf) putAttrU8(typ uint16, v uint8) {
	n.putAttr(typ, []byte{v})
}

func (n *nlBuf) putAttrString(typ uint16, s string) {
	n.putAttr(typ, append([]byte(s), 0))
}

func (n *nlBuf) startNested(typ uint16) int {
	off := len(n.b)
	var hdr [4]byte
	binary.LittleEndian.PutUint16(hdr[2:4], typ|nlaFNested)
	n.b = append(n.b, hdr[:]...)
	return off
}

func (n *nlBuf) endNested(off int) {
	l := len(n.b) - off
	binary.LittleEndian.PutUint16(n.b[off:off+2], uint16(l)) //nolint:gosec // small attr
}
