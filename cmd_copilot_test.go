package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/storage"
)

func TestCopilotHookContinuity(t *testing.T) {
	root, data := t.TempDir(), t.TempDir()
	t.Setenv("COPILOT_HOME", root)
	dir := filepath.Join(root, "session-state", "s1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.jsonl")
	write := func(lines string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(lines); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	hook := func(event, project, id string) map[string]string {
		t.Helper()
		input, err := json.Marshal(map[string]string{"sessionId": id, "cwd": project, "transcriptPath": path})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := runCopilotHook(data, event, bytes.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		var result map[string]string
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	write(`{"type":"session.start","timestamp":"2026-10-10T12:00:00Z","data":{"sessionId":"s1","context":{"cwd":"/work/app"}}}
{"type":"user.message","data":{"content":"Use SQLite.","transformedContent":"hidden context"}}
{"type":"tool.execution_complete","data":{"content":"private tool output"}}
`)
	hook("agentStop", "/work/app", "s1")
	write(`{"type":"assistant.message","data":{"content":"Next: migrate tables."}}
`)
	ctx := hook("sessionStart", "/work/app", "s2")["additionalContext"]
	if strings.Count(ctx, "Use SQLite.") != 1 || strings.Count(ctx, "Next: migrate tables.") != 1 || strings.Contains(ctx, "hidden") || strings.Contains(ctx, "private") {
		t.Fatalf("unexpected handoff: %q", ctx)
	}
	hook("sessionEnd", "/work/app", "s1")
	hook("agentStop", "/work/app", "s1")
	if got := hook("sessionStart", "/other/app", "s3"); len(got) != 0 {
		t.Fatalf("context crossed project boundary: %v", got)
	}
	store, err := storage.Open(filepath.Join(data, "yesmem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s, err := store.GetSession("copilot:s1")
	if err != nil || s.MessageCount != 2 || s.SourceAgent != "copilot" {
		t.Fatalf("wrong indexed session: %+v, %v", s, err)
	}
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), []byte("exclude_projects: [/work/app]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := hook("sessionStart", "/work/app", "s4"); len(got) != 0 {
		t.Fatalf("excluded project supplied context: %v", got)
	}
}
