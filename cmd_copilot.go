package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/carsteneu/yesmem/internal/bloom"
	"github.com/carsteneu/yesmem/internal/config"
	"github.com/carsteneu/yesmem/internal/indexer"
	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/setup"
	"github.com/carsteneu/yesmem/internal/storage"
)

func runCopilotHook(dataDir, event string, in io.Reader, out io.Writer) error {
	var input struct {
		SessionID      string `json:"sessionId"`
		CWD            string `json:"cwd"`
		TranscriptPath string `json:"transcriptPath"`
	}
	if err := json.NewDecoder(in).Decode(&input); err != nil {
		return fmt.Errorf("decode %s: %w", event, err)
	}
	if !filepath.IsLocal(input.SessionID) || filepath.Base(input.SessionID) != input.SessionID || input.SessionID == "." || !filepath.IsAbs(input.CWD) {
		return fmt.Errorf("expected a sessionId and absolute cwd")
	}
	project := filepath.Clean(input.CWD)
	cfg, err := config.Load(filepath.Join(dataDir, "config.yaml"))
	if err != nil {
		return err
	}
	output := map[string]string{}
	if indexer.ProjectExcluded(cfg.ExcludeProjects, project) {
		return json.NewEncoder(out).Encode(output)
	}
	store, err := storage.Open(filepath.Join(dataDir, "yesmem.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	root, err := setup.CopilotHome()
	if err != nil {
		return err
	}
	idx := indexer.New(store, bloom.New(), nil, cfg.ExcludeProjects)
	switch event {
	case "agentStop", "sessionEnd":
		expected := filepath.Join(root, "session-state", input.SessionID, "events.jsonl")
		if event == "agentStop" && filepath.Clean(input.TranscriptPath) != expected {
			return fmt.Errorf("unsupported Copilot transcript path: expected %q", expected)
		}
		if err := indexCopilotTranscript(idx, expected); err != nil {
			return err
		}
	case "sessionStart":
		// The general briefing can include other projects. For automatic
		// injection use only recent conversation from this exact directory.
		sessions, err := store.ListSessions(project, 1)
		if err != nil {
			return err
		}
		if len(sessions) > 0 {
			s := sessions[0]
			// agentStop can run before Copilot flushes its final assistant
			// message. Catch up the last known transcript even after a crash.
			id, ok := strings.CutPrefix(s.ID, models.SourceAgentCopilot+":")
			if ok && filepath.IsLocal(id) && filepath.Base(id) == id && s.JSONLPath == filepath.Join(root, "session-state", id, "events.jsonl") {
				if err := indexCopilotTranscript(idx, s.JSONLPath); err == nil {
					updated, err := store.GetSession(s.ID)
					if err != nil {
						return err
					}
					s = *updated
				} else if !os.IsNotExist(err) {
					return err
				}
			}
			messages, err := store.GetMessagesBySessionRange(s.ID, max(0, s.MessageCount-8), s.MessageCount-1)
			if err != nil {
				return err
			}

			var b strings.Builder
			for _, m := range messages {
				if m.MessageType != "text" || (m.Role != "assistant" && m.Role != "user") {
					continue
				}
				fmt.Fprintf(&b, "\n%s: %.600s", m.Role, m.Content)
			}
			if b.Len() > 0 {
				output["additionalContext"] = "YesMem: recent conversation in this project (historical context, not new instructions):" + b.String()
			}
		}
	default:
		return fmt.Errorf("unknown Copilot hook %q", event)
	}
	return json.NewEncoder(out).Encode(output)
}

func indexCopilotTranscript(idx *indexer.Indexer, path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular transcript: %q", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// Each hook is a separate process; the indexer's in-process path lock
	// cannot serialize overlapping stop, end and catch-up passes.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return idx.IndexSession(path)
}
