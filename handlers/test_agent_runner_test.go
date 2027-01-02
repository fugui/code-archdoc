package handlers_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/verifier"
)

type stubHandlerAgentRunner struct {
	mu          sync.Mutex
	health      agent.HealthStatus
	runDocFn    func(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error)
	continueFn  func(ctx context.Context, req agent.ContinueRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error)
	chatTurnFn  func(ctx context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error)
	probeFn     func(ctx context.Context, sessionID, expectedWorkDir string) error
	deleteFn    func(ctx context.Context, sessionID string) error
	runDocCalls int
	chatCalls   int
	interrupted []string
	deleted     []string
}

func newDefaultStubAgentRunner() *stubHandlerAgentRunner {
	return &stubHandlerAgentRunner{
		health: agent.HealthStatus{Available: true, InstanceGen: 1},
	}
}

func (s *stubHandlerAgentRunner) Name() string { return "opencode" }

func (s *stubHandlerAgentRunner) HealthCheck(_ context.Context) agent.HealthStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.health
}

func (s *stubHandlerAgentRunner) RunDocument(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
	s.mu.Lock()
	s.runDocCalls++
	fn := s.runDocFn
	gen := s.health.InstanceGen
	if gen <= 0 {
		gen = 1
	}
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, req, onEvent)
	}
	if onEvent != nil {
		onEvent(agent.AgentEvent{Type: "tool", ToolName: "read", Summary: "读取仓库源码"})
	}
	sampleFile := firstReadableFileInDir(req.WorkDir)
	slots := make(map[string]agent.SlotOutput, len(req.Slots))
	for _, sl := range req.Slots {
		var anchors []verifier.CitedAnchorCandidate
		if sampleFile != "" {
			anchors = append(anchors, verifier.CitedAnchorCandidate{
				Scope:      "repo",
				FilePath:   sampleFile,
				LineStart:  1,
				LineEnd:    2,
				SymbolKind: "file",
			})
		}
		md := fmt.Sprintf("## %s\n\n基于仓库源码 `%s` 生成的 %s 架构设计说明，完整覆盖模块边界、关键接口与容错设计要点。", sl.Title, sampleFile, sl.SlotID)
		if sl.MinChars > 0 && len([]rune(md)) < sl.MinChars {
			md += "\n\n" + strings.Repeat("架构细节与核心契约说明。", (sl.MinChars/10)+2)
		}
		out := agent.SlotOutput{
			SlotID:       sl.SlotID,
			Markdown:     md,
			CitedAnchors: anchors,
		}
		slots[sl.SlotID] = out
		if req.OnSlotCompleted != nil {
			_ = req.OnSlotCompleted(out)
		}
	}
	return &agent.DocGenResult{
		SessionID:   "ses-handler-test",
		InstanceGen: gen,
		Slots:       slots,
		Usage: agent.UsageSummary{
			PromptTokens:     120,
			CompletionTokens: 80,
		},
	}, nil
}

func (s *stubHandlerAgentRunner) ContinueSession(ctx context.Context, req agent.ContinueRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
	s.mu.Lock()
	fn := s.continueFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, req, onEvent)
	}
	return s.RunDocument(ctx, agent.DocGenRequest{
		RunAttemptID:    req.RunAttemptID,
		Model:           req.Model,
		Slots:           req.MissingSlots,
		OnSlotCompleted: req.OnSlotCompleted,
	}, onEvent)
}

func (s *stubHandlerAgentRunner) SendChatTurn(ctx context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error) {
	s.mu.Lock()
	s.chatCalls++
	fn := s.chatTurnFn
	gen := s.health.InstanceGen
	if gen <= 0 {
		gen = 1
	}
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, req, onEvent)
	}
	ans := "基于源码查证的只读回答。"
	if onEvent != nil {
		onEvent(agent.AgentEvent{Type: "delta", DeltaText: ans})
	}
	return &agent.ChatTurnResult{
		SessionID:   "ses-chat-test",
		InstanceGen: gen,
		PromptMsgID: "msg-chat-1",
		AnswerText:  ans,
		Usage: agent.UsageSummary{
			PromptTokens:     50,
			CompletionTokens: 30,
		},
	}, nil
}

func (s *stubHandlerAgentRunner) Interrupt(_ context.Context, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interrupted = append(s.interrupted, sessionID)
	return nil
}

func (s *stubHandlerAgentRunner) ProbeSession(ctx context.Context, sessionID, expectedWorkDir string) error {
	s.mu.Lock()
	fn := s.probeFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, sessionID, expectedWorkDir)
	}
	return nil
}

func (s *stubHandlerAgentRunner) DeleteSession(ctx context.Context, sessionID string) error {
	s.mu.Lock()
	s.deleted = append(s.deleted, sessionID)
	fn := s.deleteFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, sessionID)
	}
	return nil
}

func firstReadableFileInDir(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	var found string
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || found != "" {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, rErr := filepath.Rel(dir, path); rErr == nil {
			found = filepath.ToSlash(rel)
			return filepath.SkipAll
		}
		return nil
	})
	return found
}
