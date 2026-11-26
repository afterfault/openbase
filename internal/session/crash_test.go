package session

import (
	"slices"
	"testing"
)

// A sandbox crash report keeps only method names from the journal.
func TestMethodNames(t *testing.T) {
	got := methodNames([]string{"Page.navigate", "https://shop.example/?token=secret", "Runtime.evaluate", "Page.navigate password=hunter2", "", "Target.createTarget"})
	if want := []string{"Page.navigate", "Runtime.evaluate", "Target.createTarget"}; !slices.Equal(got, want) {
		t.Fatalf("methodNames = %q, want %q", got, want)
	}
}
