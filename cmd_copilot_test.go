package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/models"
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
	write(`{"type":"session.start","timestamp":"","data":{"sessionId":"s1","context":{"cwd":"/work/app"}}}
{"type":"user.message","timestamp":"bad","data":{"content":"Use SQLite.","transformedContent":"hidden context"}}
{"type":"tool.execution_complete","data":{"content":"private tool output"}}
`)
	hook("agentStop", "/work/app", "s1")
	if got := hook("sessionStart", "/work/app", "s1"); len(got) != 0 {
		t.Fatalf("replayed current session: %v", got)
	}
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
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	hook("sessionEnd", "/work/app", "s1")
	if got := hook("sessionStart", "/work/app", "s2")["additionalContext"]; got != ctx {
		t.Fatalf("lost indexed context after transcript removal: %q", got)
	}
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), []byte("exclude_projects: [/work/app]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := hook("sessionStart", "/work/app", "s4"); len(got) != 0 {
		t.Fatalf("excluded project supplied context: %v", got)
	}
}

func TestCopilotMixedFlagsRejectBeforeSetupOrUninstall(t *testing.T) {
	for _, args := range []string{"setup -i --copilot-hooks", "uninstall --copilot-hooks --yes"} {
		home := t.TempDir()
		cmd := exec.Command(os.Args[0], "-test.run=^TestLos04iDispatchCommand$")
		cmd.Env = append(los04iCleanDispatchEnv(), "HOME="+home, "COPILOT_HOME="+filepath.Join(home, ".copilot"), los04iDispatchArgsEnv+"="+args)
		out, err := cmd.CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte("--copilot-hooks must be used without other arguments")) {
			t.Fatalf("%s: %v: %s", args, err, out)
		}
		if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
			t.Fatalf("%s changed the test home: %v, %v", args, entries, err)
		}
	}
}

func TestCopilotToolHeavyHandoff(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COPILOT_HOME", t.TempDir())
	store, err := storage.Open(filepath.Join(dir, "yesmem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &models.Session{ID: "previous", Project: "/work/app", MessageCount: 20}
	if err := store.UpsertSession(s); err != nil {
		t.Fatal(err)
	}
	var msgs []models.Message
	for i := range s.MessageCount {
		kind := "text"
		if i >= 10 {
			kind = "tool_use"
		}
		msgs = append(msgs, models.Message{SessionID: s.ID, Sequence: i, Role: "assistant", MessageType: kind, Content: fmt.Sprintf("turn-%02d", i)})
	}
	if err := store.InsertMessages(msgs); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"resume", "new"} {
		var out bytes.Buffer
		input := fmt.Sprintf(`{"cwd":"/work/app","sessionId":"current","source":%q}`, source)
		if err := runCopilotHook(dir, "sessionStart", strings.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		var response map[string]string
		if err := json.Unmarshal(out.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(response["additionalContext"], "\n")
		if source == "resume" {
			if len(response) != 0 {
				t.Fatal("resumed session received unrelated history")
			}
			continue
		}
		if len(lines) != 9 {
			t.Fatalf("expected header plus eight turns: %q", lines)
		}
		for i, line := range lines[1:] {
			if want := fmt.Sprintf("assistant: turn-%02d", i+2); line != want {
				t.Fatalf("got %q, want %q", line, want)
			}
		}
	}
}

func TestCopilotTranscriptValidation(t *testing.T) {
	root, data := t.TempDir(), t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COPILOT_HOME", alias)
	dir := filepath.Join(root, "session-state", "s1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.jsonl")
	stop := func(id, cwd, transcript string) error {
		input := fmt.Sprintf(`{"sessionId":%q,"cwd":%q,"transcriptPath":%q}`, id, cwd, transcript)
		return runCopilotHook(data, "agentStop", strings.NewReader(input), io.Discard)
	}
	if err := stop("s1", "/project", path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing stop transcript: %v", err)
	}
	if err := os.WriteFile(path, []byte("{\"type\":\"session.start\",\"data\":{\"sessionId\":\"s1\",\"context\":{\"cwd\":\"/project\"}}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := stop("s1", "/project", path); err != nil {
		t.Fatalf("trusted root alias: %v", err)
	}
	for _, args := range [][3]string{{"../s1", "/project", path}, {".", "/project", path}, {"", "/project", path}, {"s1", "relative", path}, {"s1", "/project", path + ".other"}} {
		if err := stop(args[0], args[1], args[2]); err == nil {
			t.Fatalf("accepted invalid hook: %q", args)
		}
	}
	other := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(dir, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, dir); err != nil {
		t.Fatal(err)
	}
	if err := stop("s1", "/project", path); err == nil {
		t.Fatal("followed symlinked session directory")
	}
}
