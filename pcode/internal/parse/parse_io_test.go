// SPDX-License-Identifier: Apache-2.0

package parse

import (
	"strings"
	"testing"
)

func TestParsePutGet(t *testing.T) {
	req, err := Parse([]string{"web", "put", "./a.txt", "docs/a.txt"})
	if err != nil || req.Kind != KindPut || req.LocalPath != "./a.txt" || req.RemotePath != "docs/a.txt" {
		t.Fatalf("put: %+v %v", req, err)
	}
	req, err = Parse([]string{"web", "get", "docs/a.txt", "-"})
	if err != nil || req.Kind != KindGet || req.RemotePath != "docs/a.txt" || req.LocalPath != "-" {
		t.Fatalf("get: %+v %v", req, err)
	}
	for _, bad := range [][]string{
		{"web", "put", "a.txt"},
		{"web", "put", "a", "b", "c"},
		{"web", "get", "", "x"},
	} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("expected usage error for %q", bad)
		}
	}
}

func TestParseAIPromptFile(t *testing.T) {
	req, err := Parse([]string{"web", "ai", "--model", "m", "--prompt-file", "brief.md", "feat"})
	if err != nil || req.PromptFile != "brief.md" || req.Title != "feat" || req.Prompt != "" || req.Model != "m" {
		t.Fatalf("%+v %v", req, err)
	}
	req, err = Parse([]string{"web", "ai", "--prompt-file=-", "feat"})
	if err != nil || req.PromptFile != "-" {
		t.Fatalf("%+v %v", req, err)
	}
	if _, err := Parse([]string{"web", "ai", "--prompt-file", "brief.md", "feat", "inline too"}); err == nil || !strings.Contains(err.Error(), "only the chat title") {
		t.Fatalf("prompt file plus inline prompt should fail: %v", err)
	}
}

func TestParseAIRejectsEmptyPrompt(t *testing.T) {
	for _, args := range [][]string{
		{"web", "ai", "feat", ""},
		{"web", "ai", "feat", "  ", "\n"},
	} {
		if _, err := Parse(args); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("%q: err=%v", args, err)
		}
	}
}
