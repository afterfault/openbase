// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package llms

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sources are the documents llms-full.txt carries in full, in order.
var sources = []string{
	"docs/agents/SETUP.md",
	"docs/quickstart.md",
	"docs/mcp.md",
	"docs/local-mode.md",
	"docs/cli-browse.md",
	"docs/compatibility.md",
	"docs/choosing-a-runtime.md",
}

func build(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	b.Write(Index)
	for _, s := range sources {
		body, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(s)))
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString("\n\n---\n\nSource: https://github.com/afterfault/openbase/blob/main/" + s + "\n\n")
		b.Write(bytes.TrimSpace(body))
		b.WriteString("\n")
	}
	return b.Bytes()
}

// TestLLMSFullIsCurrent fails when llms-full.txt no longer matches llms.txt
// and the documents it is built from. OPENBASE_UPDATE_LLMS=1 rewrites it.
func TestLLMSFullIsCurrent(t *testing.T) {
	want := build(t)
	if os.Getenv("OPENBASE_UPDATE_LLMS") == "1" {
		if err := os.WriteFile("llms-full.txt", want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile("llms-full.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("docs/llms/llms-full.txt is out of date; run make llms")
	}
	if !bytes.Equal(got, Full) {
		t.Fatal("the embedded Full differs from llms-full.txt")
	}
}

// TestLLMSIndexListsSources keeps llms.txt's links and the sources in step.
func TestLLMSIndexListsSources(t *testing.T) {
	for _, s := range sources {
		if !strings.Contains(string(Index), "/blob/main/"+s+")") {
			t.Errorf("llms.txt does not link %s", s)
		}
	}
	if !bytes.HasPrefix(Index, []byte("# OpenBase\n\n> ")) {
		t.Error("llms.txt must start with an H1 and a blockquote summary (llmstxt.org)")
	}
}
