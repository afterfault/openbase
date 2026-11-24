package api

import (
	"bytes"
	"testing"
)

func TestLiveMethodsAllowOnlyViewing(t *testing.T) {
	for _, m := range []string{"Page.startScreencast", "Input.dispatchMouseEvent", "Input.dispatchKeyEvent", "Page.navigate"} {
		if !liveMethods[m] {
			t.Errorf("%s should be allowed", m)
		}
	}
	for _, m := range []string{"Runtime.evaluate", "Network.getCookies", "Storage.getCookies", "Target.createTarget", "Browser.close", "Page.setDownloadBehavior", "Fetch.enable"} {
		if liveMethods[m] {
			t.Errorf("%s must not be reachable from live view", m)
		}
	}
}

func TestViewerIsSelfContained(t *testing.T) {
	if len(viewerHTML) == 0 {
		t.Fatal("viewer not embedded")
	}
	for _, bad := range []string{"http://", "https://", "<link", "src=\"/"} {
		if bytes.Contains(viewerHTML, []byte(bad)) {
			t.Errorf("viewer references an external resource: %s", bad)
		}
	}
}
