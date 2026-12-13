// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"
)

func TestBinaryFrame(t *testing.T) {
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3, 0xff, 0xd9}
	msg, _ := json.Marshal(map[string]any{"method": "Page.screencastFrame", "params": map[string]any{
		"data": base64.StdEncoding.EncodeToString(jpeg), "sessionId": 7,
		"metadata": map[string]any{"deviceWidth": 1280, "deviceHeight": 720, "offsetTop": 0, "pageScaleFactor": 1, "scrollOffsetX": 0, "scrollOffsetY": 0},
	}})
	out, session, ok := binaryFrame(msg)
	if !ok || session != 7 {
		t.Fatalf("ok=%v session=%d", ok, session)
	}
	n := binary.BigEndian.Uint32(out)
	var head struct {
		SessionID int64 `json:"sessionId"`
		Metadata  struct{ DeviceWidth, DeviceHeight float64 }
	}
	if err := json.Unmarshal(out[4:4+n], &head); err != nil || head.SessionID != 7 || head.Metadata.DeviceWidth != 1280 || head.Metadata.DeviceHeight != 720 {
		t.Fatalf("header %s: %v", out[4:4+n], err)
	}
	if !bytes.Equal(out[4+n:], jpeg) {
		t.Fatal("JPEG bytes changed")
	}
	for _, other := range []string{
		`{"id":3,"result":{}}`,
		`{"method":"Page.frameNavigated","params":{"note":"Page.screencastFrame"}}`,
		`{"method":"Page.screencastFrame","params":{"data":"not base64!","sessionId":1}}`,
		`not json "Page.screencastFrame"`,
	} {
		if _, _, ok := binaryFrame([]byte(other)); ok {
			t.Errorf("%s read as a frame", other)
		}
	}
}

func TestFitParams(t *testing.T) {
	p, err := fitParams(json.RawMessage(`{"width":1600,"height":900,"deviceScaleFactor":1.25,"mobile":false,"screenWidth":99999,"positionX":5,"displayFeature":{"orientation":"vertical"}}`))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(p, &got)
	if len(got) != 4 || got["width"] != 1600.0 || got["height"] != 900.0 || got["deviceScaleFactor"] != 1.25 || got["mobile"] != false {
		t.Fatalf("params %s", p)
	}
	if p, err := fitParams(json.RawMessage(`{"width":1600,"height":900,"deviceScaleFactor":0}`)); err != nil || !bytes.Contains(p, []byte(`"deviceScaleFactor":0`)) {
		t.Fatalf("scale 0 keeps the browser's own: %s %v", p, err)
	}
	for _, bad := range []string{
		`{"width":1600,"height":900,"deviceScaleFactor":0.5}`,
		`{"width":100,"height":900,"deviceScaleFactor":1}`,
		`{"width":5000,"height":900,"deviceScaleFactor":1}`,
		`{"width":1600,"height":9000,"deviceScaleFactor":1}`,
		`{"width":1600,"height":900,"deviceScaleFactor":3}`,
		`{"width":"1600","height":900,"deviceScaleFactor":1}`,
		`[]`,
	} {
		if _, err := fitParams(json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestServerAckIDsFitChromiumsInt32(t *testing.T) {
	if serverAckID+serverAckIDs > math.MaxInt32 {
		t.Fatal("Chromium refuses a message id above 2^31-1")
	}
}

func TestFitIsAPersonsMethod(t *testing.T) {
	if !liveMethods["Emulation.setDeviceMetricsOverride"] || watchMethods["Emulation.setDeviceMetricsOverride"] {
		t.Fatal("only a link that can send input may lay the page out at its window's size")
	}
}
