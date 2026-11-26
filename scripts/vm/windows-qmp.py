#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

"""Minimal QMP client for the term-win VM: screendump, keys, typing, mouse clicks, power-down.

usage: windows-qmp.py <qmp.sock> screendump <out.png>
       windows-qmp.py <qmp.sock> key <combo> [combo...]     (e.g. ctrl-l, ret, alt-f4, win-r)
       windows-qmp.py <qmp.sock> type <text>
       windows-qmp.py <qmp.sock> click <x> <y> [left|right|middle]
       windows-qmp.py <qmp.sock> powerdown
       windows-qmp.py <qmp.sock> raw '<json command>'
"""
import json, os, socket, subprocess, sys, tempfile, time

ALIASES = {"enter": "ret", "return": "ret", "escape": "esc", "win": "meta_l", "super": "meta_l",
           "cmd": "meta_l", "del": "delete", "space": "spc", "bs": "backspace", "pgup": "pgup",
           "pgdn": "pgdn", "ctl": "ctrl", "control": "ctrl"}
PLAIN = {" ": "spc", "-": "minus", "=": "equal", "[": "bracket_left", "]": "bracket_right",
         "\\": "backslash", ";": "semicolon", "'": "apostrophe", ",": "comma", ".": "dot",
         "/": "slash", "`": "grave_accent", "\n": "ret", "\t": "tab"}
SHIFTED = {"!": "1", "@": "2", "#": "3", "$": "4", "%": "5", "^": "6", "&": "7", "*": "8",
           "(": "9", ")": "0", "_": "minus", "+": "equal", "{": "bracket_left",
           "}": "bracket_right", "|": "backslash", ":": "semicolon", '"': "apostrophe",
           "<": "comma", ">": "dot", "?": "slash", "~": "grave_accent"}


class QMP:
    def __init__(self, path):
        self.s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.s.settimeout(60)
        self.s.connect(path)
        self.f = self.s.makefile("rwb")
        self.f.readline()  # greeting
        self.cmd("qmp_capabilities")

    def cmd(self, name, **args):
        msg = {"execute": name}
        if args:
            msg["arguments"] = args
        self.f.write((json.dumps(msg) + "\n").encode())
        self.f.flush()
        while True:
            line = self.f.readline()
            if not line:
                sys.exit("qmp: connection closed")
            r = json.loads(line)
            if "event" in r:
                continue
            if "error" in r:
                sys.exit("qmp error in %s: %s" % (name, r["error"].get("desc", r["error"])))
            return r.get("return")


def keyspec(name):
    name = ALIASES.get(name.lower(), name.lower()) if len(name) > 1 else name.lower()
    return {"type": "qcode", "data": name}


def char_keys(ch):
    if ch in PLAIN:
        return [PLAIN[ch]]
    if ch in SHIFTED:
        return ["shift", SHIFTED[ch]]
    if ch.isascii() and ch.isalpha():
        return ["shift", ch.lower()] if ch.isupper() else [ch]
    if ch.isascii() and ch.isdigit():
        return [ch]
    sys.exit("type: unsupported character %r" % ch)


def press(q, names, hold=0.06, gap=0.05):
    """Press a chord: key-down each key in order, hold, key-up in reverse. Explicit events, so
    consecutive presses never overlap (send-key releases on a timer and can drop keys under load)."""
    keys = [keyspec(k) for k in names]
    for k in keys:
        q.cmd("input-send-event", events=[{"type": "key", "data": {"down": True, "key": k}}])
        time.sleep(0.01)
    time.sleep(hold)
    for k in reversed(keys):
        q.cmd("input-send-event", events=[{"type": "key", "data": {"down": False, "key": k}}])
        time.sleep(0.01)
    time.sleep(gap)


def screen_size(q):
    fd, tmp = tempfile.mkstemp(suffix=".ppm", dir=os.path.dirname(os.path.abspath(sys.argv[1])))
    os.close(fd)
    try:
        q.cmd("screendump", filename=tmp)
        with open(tmp, "rb") as fh:
            toks = []
            while len(toks) < 3:
                line = fh.readline()
                if not line.startswith(b"#"):
                    toks += line.split()
        return int(toks[1]), int(toks[2])
    finally:
        os.unlink(tmp)


def main():
    if len(sys.argv) < 3:
        sys.exit(__doc__)
    sock, op, args = sys.argv[1], sys.argv[2], sys.argv[3:]
    q = QMP(sock)
    if op == "screendump":
        out = os.path.abspath(args[0])
        try:
            q.cmd("screendump", filename=out, format="png")
        except SystemExit:
            ppm = out + ".ppm"
            q.cmd("screendump", filename=ppm)
            subprocess.run(["convert", ppm, out], check=True)
            os.unlink(ppm)
    elif op == "key":
        for combo in args:
            parts = combo.split("-") if combo not in ("-",) else ["minus"]
            press(q, parts, hold=0.08, gap=0.15)
    elif op == "type":
        text = " ".join(args)
        for ch in text:
            press(q, char_keys(ch))
    elif op == "click":
        x, y = int(args[0]), int(args[1])
        button = args[2] if len(args) > 2 else "left"
        w, h = screen_size(q)
        if not (0 <= x < w and 0 <= y < h):
            sys.exit("click: (%d,%d) outside the %dx%d screen" % (x, y, w, h))
        ax = round(x * 32767 / max(w - 1, 1))
        ay = round(y * 32767 / max(h - 1, 1))
        q.cmd("input-send-event", events=[{"type": "abs", "data": {"axis": "x", "value": ax}},
                                          {"type": "abs", "data": {"axis": "y", "value": ay}}])
        time.sleep(0.05)
        q.cmd("input-send-event", events=[{"type": "btn", "data": {"down": True, "button": button}}])
        time.sleep(0.08)
        q.cmd("input-send-event", events=[{"type": "btn", "data": {"down": False, "button": button}}])
        print("clicked %s at %d,%d on %dx%d" % (button, x, y, w, h))
    elif op == "powerdown":
        q.cmd("system_powerdown")
    elif op == "raw":
        msg = json.loads(args[0])
        print(json.dumps(q.cmd(msg["execute"], **msg.get("arguments", {}))))
    else:
        sys.exit("unknown op " + op)


if __name__ == "__main__":
    main()
