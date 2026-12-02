package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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

func configureCopilotHooksOnly(args []string, install bool) error {
	if len(args) != 1 || args[0] != "--copilot-hooks" {
		return errors.New("--copilot-hooks must be used without other arguments")
	}
	return setup.ConfigureCopilotHooks(install)
}

func runCopilotHook(dataDir, event string, in io.Reader, out io.Writer) error {
	var input struct {
		SessionID      string `json:"sessionId"`
		CWD            string `json:"cwd"`
		Source         string `json:"source"`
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
	if indexer.ProjectExcluded(cfg.ExcludeProjects, project) || (event == "sessionStart" && input.Source == "resume") {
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
		// Only agentStop supplies transcriptPath. The root itself may be
		// aliased (for example /var on macOS), not its session descendants.
		if event == "agentStop" && filepath.Clean(input.TranscriptPath) != expected {
			resolved, err := filepath.EvalSymlinks(root)
			if err != nil {
				return err
			}
			path := filepath.Clean(input.TranscriptPath)
			inputRoot := filepath.Dir(filepath.Dir(filepath.Dir(path)))
			if !filepath.IsAbs(path) || path != filepath.Join(inputRoot, "session-state", input.SessionID, "events.jsonl") {
				return fmt.Errorf("unsupported Copilot transcript path: expected %q", expected)
			}
			inputRoot, err = filepath.EvalSymlinks(inputRoot)
			if err != nil || inputRoot != resolved {
				return fmt.Errorf("unsupported Copilot transcript path: expected %q", expected)
			}
		}
		if err := indexCopilotTranscript(idx, expected); err != nil {
			if event != "sessionEnd" || !errors.Is(err, os.ErrNotExist) {
				return err
			}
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
			if s.ID == models.NormalizeSessionID(models.SourceAgentCopilot, input.SessionID) {
				return json.NewEncoder(out).Encode(output)
			}
			// agentStop can run before Copilot flushes its final assistant
			// message. Catch up the last known transcript even after a crash.
			id, ok := strings.CutPrefix(s.ID, models.SourceAgentCopilot+":")
			if ok && filepath.IsLocal(id) && filepath.Base(id) == id && s.JSONLPath == filepath.Join(root, "session-state", id, "events.jsonl") {
				if err := indexCopilotTranscript(idx, s.JSONLPath); err != nil {
					switch {
					case errors.Is(err, os.ErrNotExist):
						// An expired transcript may still have indexed messages.
					case errors.Is(err, os.ErrPermission):
						log.Printf("cannot refresh Copilot transcript %q; using indexed messages: %v", s.JSONLPath, err)
					default:
						return err
					}
				}
			}
			rows, err := store.MessagesDB().Query(`SELECT role, content FROM (
				SELECT role, substr(content, 1, 600) AS content, sequence FROM messages
				WHERE session_id = ? AND message_type = 'text' AND role IN ('user', 'assistant')
				ORDER BY sequence DESC LIMIT 8
			) ORDER BY sequence`, s.ID)
			if err != nil {
				return err
			}
			defer rows.Close()
			var b strings.Builder
			for rows.Next() {
				var role, content string
				if err := rows.Scan(&role, &content); err != nil {
					return err
				}
				fmt.Fprintf(&b, "\n%s: %s", role, content)
			}
			if err := rows.Err(); err != nil {
				return err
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
	sessionDir := filepath.Dir(path)
	for _, dir := range []string{filepath.Dir(sessionDir), sessionDir} {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("not a session directory: %q", dir)
		}
	}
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
