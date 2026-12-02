package parser

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/carsteneu/yesmem/internal/models"
)

func isCopilotPath(path string) bool {
	return filepath.Base(path) == "events.jsonl" && filepath.Base(filepath.Dir(filepath.Dir(path))) == "session-state"
}

type copilotEvent struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	AgentID   string `json:"agentId"`
	Data      struct {
		SessionID string `json:"sessionId"`
		Context   struct {
			CWD    string `json:"cwd"`
			Branch string `json:"branch"`
		} `json:"context"`
		Content string `json:"content"`
		Model   string `json:"model"`
	} `json:"data"`
}

type copilotSink struct {
	meta     SessionMeta
	messages []models.Message
	baseSeq  int
}

func (s *copilotSink) count() int { return len(s.messages) }

func (s *copilotSink) consume(line []byte) {
	var e copilotEvent
	if json.Unmarshal(line, &e) != nil || e.AgentID != "" {
		return
	}
	switch e.Type {
	case "session.start":
		s.meta.SessionID = e.Data.SessionID
		s.meta.Project = e.Data.Context.CWD
		s.meta.GitBranch = e.Data.Context.Branch
		s.meta.StartedAt = parseTimestamp(e.Timestamp)
	case "user.message", "assistant.message":
		if strings.TrimSpace(e.Data.Content) == "" {
			return
		}
		role := strings.TrimSuffix(e.Type, ".message")
		if role == "user" && s.meta.FirstUserMessage == "" {
			s.meta.FirstUserMessage = e.Data.Content
		}
		ts := parseTimestamp(e.Timestamp)
		s.messages = append(s.messages, models.Message{
			SessionID: s.meta.SessionID, SourceAgent: models.SourceAgentCopilot,
			Role: role, MessageType: "text", Content: e.Data.Content, Model: e.Data.Model,
			Timestamp: ts, Sequence: s.baseSeq + len(s.messages),
		})
		if !ts.IsZero() {
			s.meta.EndedAt = ts
		}
	}
}

func parseCopilotTail(path string, offset int64, baseSeq int) (*TailResult, error) {
	s := copilotSink{baseSeq: baseSeq, meta: SessionMeta{SourceAgent: models.SourceAgentCopilot}}
	res, err := scanSession(path, offset, false, &s)
	if err != nil {
		return nil, err
	}
	if offset == 0 && (s.meta.SessionID != filepath.Base(filepath.Dir(path)) || !filepath.IsAbs(s.meta.Project)) {
		return nil, fmt.Errorf("invalid Copilot session.start header in %q", path)
	}
	return &TailResult{Messages: s.messages, Meta: &s.meta, NewOffset: res.Complete,
		CompleteCount: res.CompleteCount, PrefixHash: res.PrefixHash}, nil
}
