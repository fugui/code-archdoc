package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/drift"
	"code-archdoc/pkg/security"
	"code-archdoc/pkg/verifier"

	"github.com/google/uuid"
	"gorm.io/datatypes"
)

// WithAgentRunner 将 Canvas Studio 精修与问答统一收归单常驻 OpenCode（ADR-15 D-2.3）。
func (s *ChatService) WithAgentRunner(runner agent.AgentRunner) *ChatService {
	s.agentRunner = runner
	return s
}

// SessionHandoffDecision 判定现有 ChatSession 是否可复用，或因实例重启/提交切换/参考文档解绑变更/权限切换而无感重建。
type SessionHandoffDecision struct {
	ReuseSession            bool
	RebuildReason           string
	NeedBaselineAlignment   bool
	BaselineAlignmentPrompt string
}

// DecideChatSessionHandoff 纯函数判定同 Session 接力、手工编辑基线对齐与无感重建（ADR-15 D-2.3）。
func DecideChatSessionHandoff(
	session *models.ChatSession,
	runnerInstanceGen int64,
	operatorID uint,
	currentCommitSHA string,
	currentRefDocsDigest string,
	currentRevisionNo int,
	lastMsgBaseRevNo int,
	currentSections []models.DocumentSectionSnapshot,
	targetSlotID string,
) SessionHandoffDecision {
	if session == nil || strings.TrimSpace(session.AgentSessionID) == "" {
		return SessionHandoffDecision{ReuseSession: false, RebuildReason: "no_agent_session"}
	}
	if session.CreatedBy != operatorID {
		return SessionHandoffDecision{ReuseSession: false, RebuildReason: "operator_changed"}
	}
	if runnerInstanceGen > 0 && session.InstanceGen != runnerInstanceGen {
		return SessionHandoffDecision{ReuseSession: false, RebuildReason: "instance_restarted"}
	}
	if strings.TrimSpace(session.BaseCommitSHA) != strings.TrimSpace(currentCommitSHA) {
		return SessionHandoffDecision{ReuseSession: false, RebuildReason: "commit_changed"}
	}
	if strings.TrimSpace(session.RefDocsDigest) != strings.TrimSpace(currentRefDocsDigest) {
		return SessionHandoffDecision{ReuseSession: false, RebuildReason: "ref_docs_changed"}
	}

	dec := SessionHandoffDecision{ReuseSession: true}
	if lastMsgBaseRevNo > 0 && currentRevisionNo > lastMsgBaseRevNo {
		dec.NeedBaselineAlignment = true
		dec.BaselineAlignmentPrompt = buildManualEditAlignmentPrompt(currentRevisionNo, currentSections, targetSlotID)
	}
	return dec
}

func buildManualEditAlignmentPrompt(currentRevNo int, sections []models.DocumentSectionSnapshot, targetSlotID string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "【人工基线对齐通知】当前文档已推进至修订 v%d（此前存在人工直编、部分采纳或拒绝提案），请严格以下方最新人工正文为唯一基线继续回答或精修：\n\n", currentRevNo)
	for _, sec := range sections {
		if targetSlotID != "" && targetSlotID != globalChatSlotID && sec.SlotID != targetSlotID {
			continue
		}
		fmt.Fprintf(&sb, "### slot_id: %s (%s, ownership=%s)\n%s\n\n", sec.SlotID, sec.Title, sec.Ownership, strings.TrimSpace(sec.Markdown))
	}
	return sb.String()
}

// executeRefineStreamWithAgentRunner 通过单常驻 OpenCode 执行 Canvas Studio Ask / Single / Global / Batch 精修（ADR-15 D-2.3 & D-4）。
func (s *ChatService) executeRefineStreamWithAgentRunner(
	ctx context.Context,
	prep *PreparedChatRefine,
	safeEmit func(event string, payload any) error,
) {
	hc := s.agentRunner.HealthCheck(ctx)
	if !hc.Available {
		s.cleanupAbortedRefine(prep, "ENGINE_UNAVAILABLE")
		_ = safeEmit("error", map[string]any{
			"code":  "ENGINE_UNAVAILABLE",
			"error": "OpenCode 运行时不可用: " + hc.Reason,
		})
		return
	}

	refDocsDigest := ComputeRefDocsDigest(prep.RefDocSnapshots)
	lastBaseRevNo := 0
	if historyMsgs, hErr := s.chatRepo.ListMessages(ctx, prep.Session.ID); hErr == nil {
		for i := len(historyMsgs) - 1; i >= 0; i-- {
			m := historyMsgs[i]
			if m.ID == prep.AssistantMsg.ID || m.Role != "assistant" {
				continue
			}
			if m.BaseRevisionNo > 0 {
				lastBaseRevNo = m.BaseRevisionNo
				break
			}
		}
	}

	decision := DecideChatSessionHandoff(
		prep.Session, hc.InstanceGen, prep.OperatorID, prep.CurrentRev.CommitSHA, refDocsDigest,
		prep.CurrentRev.RevisionNo, lastBaseRevNo, prep.Sections, prep.TargetSlot.SlotID,
	)

	workDir := prep.ScopeRoot
	var cleanupView func()
	if s.snapSvc != nil && s.masterRepo != nil {
		if repo, rErr := s.masterRepo.GetRepository(ctx, prep.Doc.RepoID); rErr == nil && repo != nil {
			if repoRoot, commitSHA, sErr := s.snapSvc.EnsureSandboxSynced(ctx, repo, prep.Doc.RefName); sErr == nil {
				if vDir, cleanFn, vErr := s.snapSvc.ExportReadOnlySubmoduleView(ctx, prep.Doc.RepoID, repoRoot, commitSHA, prep.Doc.Subdirectory); vErr == nil {
					workDir = vDir
					cleanupView = cleanFn
				}
			}
		}
	}
	if cleanupView != nil {
		defer cleanupView()
	}

	modelRef := agent.ModelRef{
		ProviderID: "archdoc_ep",
		ModelID:    strings.TrimSpace(prep.Endpoint.ModelName),
		BaseURL:    strings.TrimSpace(prep.Endpoint.BaseURL),
		APIKey:     prep.Endpoint.APIKey,
		Label:      truncateRunes("[opencode] "+prep.ModelName, 128),
	}

	allowedSlots := buildAllowedChatSlots(prep)
	promptText := buildChatAgentPrompt(prep, allowedSlots, !decision.ReuseSession)

	reuseID := ""
	reuseGen := int64(0)
	if decision.ReuseSession {
		reuseID = prep.Session.AgentSessionID
		reuseGen = prep.Session.InstanceGen
	}

	runAttemptID := uuid.NewString()
	taskTimeout := time.Duration(config.AppConfig.OpenCode.EffectiveTimeoutSeconds()) * time.Second
	idleTimeout := time.Duration(config.AppConfig.OpenCode.EffectiveIdleTimeoutSeconds()) * time.Second
	started := time.Now()

	turnRes, turnErr := s.agentRunner.SendChatTurn(ctx, agent.ChatTurnRequest{
		SessionID:               reuseID,
		InstanceGen:             reuseGen,
		RunAttemptID:            runAttemptID,
		BaseRevisionNo:          prep.CurrentRev.RevisionNo,
		WorkDir:                 workDir,
		Model:                   modelRef,
		Prompt:                  promptText,
		BaselineAlignmentPrompt: decision.BaselineAlignmentPrompt,
		TaskTimeout:             taskTimeout,
		IdleTimeout:             idleTimeout,
	}, func(ev agent.AgentEvent) {
		switch ev.Type {
		case "delta":
			if ev.DeltaText != "" {
				_ = safeEmit("delta", map[string]any{"text": ev.DeltaText})
			}
		case "tool":
			_ = safeEmit("tool_call", map[string]any{"tool": ev.ToolName, "summary": ev.Summary})
		}
	})

	latencyMs := time.Since(started).Milliseconds()
	s.recordChatAgentUsage(ctx, prep, runAttemptID, modelRef.Label, turnRes, latencyMs, turnErr)

	if turnErr != nil {
		code := "AGENT_RUN_FAILED"
		if errors.Is(turnErr, agent.ErrSecretBlocked) {
			code = "VERIFIER_BLOCKED"
		} else if errors.Is(turnErr, agent.ErrInterrupted) || ctx.Err() != nil {
			code = "CLIENT_DISCONNECTED"
		}
		s.cleanupAbortedRefine(prep, code)
		_ = safeEmit("error", map[string]any{"code": code, "error": turnErr.Error()})
		return
	}

	// 持久化同 Session 接力坐标（严禁保存任何密码）
	_ = s.chatRepo.UpdateSessionFields(ctx, prep.Session.ID, map[string]any{
		"instance_gen":     turnRes.InstanceGen,
		"agent_session_id": turnRes.SessionID,
		"base_commit_sha":  prep.CurrentRev.CommitSHA,
		"ref_docs_digest":  refDocsDigest,
	})

	// Gate 4 全通道硬扫描（Ask 回答与未采纳提案均强制不可关闭）
	redactor := s.redactor
	if redactor == nil {
		redactor = security.NewSecretRedactor()
	}
	if findings := verifier.ScanChannelText(redactor, "chat_answer", turnRes.AnswerText); len(findings) > 0 {
		s.cleanupAbortedRefine(prep, "VERIFIER_BLOCKED")
		_ = safeEmit("error", map[string]any{
			"code":     "VERIFIER_BLOCKED",
			"error":    "助手输出命中 Gate 4 明文凭据硬阻断，已拦截落库与展示",
			"findings": findings,
		})
		return
	}

	prep.AssistantMsg.Content = turnRes.AnswerText
	prep.AssistantMsg.PromptMsgID = turnRes.PromptMsgID
	prep.AssistantMsg.ModelName = modelRef.Label

	if prep.Mode == models.ChatModeAsk {
		prep.AssistantMsg.ProposalStatus = models.ProposalStatusNone
		_ = s.chatRepo.UpdateMessage(ctx, prep.AssistantMsg)
		_ = safeEmit("done", map[string]any{
			"message_id":       prep.AssistantMsg.ID,
			"agent_session_id": turnRes.SessionID,
			"prompt_msg_id":    turnRes.PromptMsgID,
			"reused_session":   decision.ReuseSession && !turnRes.RebuiltSession,
			"rebuilt_session":  turnRes.RebuiltSession || !decision.ReuseSession,
		})
		return
	}

	// Refine 写模式：解析单/多槽位修改提案、执行 Gate 4 + Mermaid 预检并落库 ProposalItem
	proposedBySlot := extractProposedSlots(turnRes.AnswerText, allowedSlots, prep.TargetSlot.SlotID)
	if len(proposedBySlot) == 0 {
		prep.AssistantMsg.ProposalStatus = models.ProposalStatusNone
		_ = s.chatRepo.UpdateMessage(ctx, prep.AssistantMsg)
		_ = safeEmit("done", map[string]any{
			"message_id":       prep.AssistantMsg.ID,
			"agent_session_id": turnRes.SessionID,
			"prompt_msg_id":    turnRes.PromptMsgID,
		})
		return
	}

	secMap := make(map[string]models.DocumentSectionSnapshot, len(prep.Sections))
	for _, sn := range prep.Sections {
		secMap[sn.SlotID] = sn
	}

	var createdItems []ChatProposalItemVO
	var affectedSlots []string
	var firstBefore, firstAfter, firstDiff string
	var combinedPreview ChatVerifierPreviewVO
	combinedPreview.CanApprove = true
	combinedPreview.Issues = []ChatVerifierIssueVO{}

	for slotID, out := range proposedBySlot {
		sn, ok := secMap[slotID]
		if !ok || sn.Ownership == models.OwnershipLocked {
			continue
		}
		afterMD := strings.TrimSpace(out.Markdown)
		if afterMD == "" || afterMD == strings.TrimSpace(sn.Markdown) {
			continue
		}
		// 对每个未采纳提案项强制执行不可关闭 Gate 4 凭据拦截
		secFindings := verifier.ScanChannelText(redactor, slotID, afterMD)
		if len(secFindings) > 0 {
			s.cleanupAbortedRefine(prep, "VERIFIER_BLOCKED")
			_ = safeEmit("error", map[string]any{
				"code":     "VERIFIER_BLOCKED",
				"error":    fmt.Sprintf("章节 %s 的精修提案命中 Gate 4 明文凭据硬阻断，已拦截落库", slotID),
				"findings": secFindings,
			})
			return
		}

		udiff, _, _ := drift.ComputeUnifiedDiff(sn.Markdown, afterMD)
		var vPolicy doctype.VerifyPolicy
		if prep.DocTypeBundle != nil && prep.DocTypeBundle.Meta.VerifyPolicy != nil {
			vPolicy = *prep.DocTypeBundle.Meta.VerifyPolicy
		}
		mermaidIssues := verifier.RunMermaidGate(slotID, afterMD, vPolicy)
		itemPreview := ChatVerifierPreviewVO{
			CanApprove: len(mermaidIssues) == 0,
			ErrorCount: len(mermaidIssues),
			Issues:     []ChatVerifierIssueVO{},
		}
		for _, mi := range mermaidIssues {
			iss := ChatVerifierIssueVO{
				Kind:     "mermaid",
				Severity: "error",
				Message:  mi.Message,
				SlotID:   slotID,
			}
			itemPreview.Issues = append(itemPreview.Issues, iss)
			combinedPreview.Issues = append(combinedPreview.Issues, iss)
			combinedPreview.ErrorCount++
			combinedPreview.CanApprove = false
		}
		previewJSON, _ := json.Marshal(itemPreview)
		anchorsJSON, _ := json.Marshal(candidatesToEvidenceAnchors(out.CitedAnchors))
		cidsJSON, _ := json.Marshal(prep.CommentIDs)

		item := &models.ChatProposalItem{
			MessageID:               prep.AssistantMsg.ID,
			DocumentID:              prep.Doc.ID,
			SlotID:                  slotID,
			BaseRevisionNo:          prep.CurrentRev.RevisionNo,
			ProposedBeforeMD:        sn.Markdown,
			ProposedAfterMD:         afterMD,
			UnifiedDiff:             udiff,
			CitedAnchorsJSON:        datatypes.JSON(anchorsJSON),
			VerifierPreviewJSON:     datatypes.JSON(previewJSON),
			AddressedCommentIDsJSON: datatypes.JSON(cidsJSON),
			Status:                  models.ProposalStatusPending,
		}
		if err := s.chatRepo.CreateProposalItem(ctx, item); err != nil {
			continue
		}
		affectedSlots = append(affectedSlots, slotID)
		if firstDiff == "" {
			firstBefore = sn.Markdown
			firstAfter = afterMD
			firstDiff = udiff
		}
		createdItems = append(createdItems, toChatProposalItemVO(*item, sn.Title))
	}

	if len(createdItems) > 0 {
		if supersededCids, sErr := s.chatRepo.SupersedePendingProposalsBySlots(ctx, prep.Doc.ID, affectedSlots, prep.AssistantMsg.ID); sErr == nil && len(supersededCids) > 0 && s.reviewRepo != nil {
			_ = s.reviewRepo.RevertProposedByCommentIDs(ctx, prep.Doc.ID, supersededCids)
		}
		if len(prep.CommentIDs) > 0 && s.reviewRepo != nil {
			_ = s.reviewRepo.MarkProposed(ctx, prep.Doc.ID, prep.CommentIDs, prep.AssistantMsg.ID)
		}
		prep.AssistantMsg.ProposedBeforeMD = firstBefore
		prep.AssistantMsg.ProposedAfterMD = firstAfter
		prep.AssistantMsg.UnifiedDiff = firstDiff
		prep.AssistantMsg.ProposalStatus = models.ProposalStatusPending
		if pJSON, err := json.Marshal(combinedPreview); err == nil {
			prep.AssistantMsg.VerifierPreviewJSON = datatypes.JSON(pJSON)
		}
		_ = s.chatRepo.UpdateMessage(ctx, prep.AssistantMsg)

		_ = safeEmit("diff_proposal", map[string]any{
			"message_id":     prep.AssistantMsg.ID,
			"slot_id":        createdItems[0].SlotID,
			"before_md":      firstBefore,
			"after_md":       firstAfter,
			"unified_diff":   firstDiff,
			"proposal_items": createdItems,
		})
		_ = safeEmit("verifier_preview", combinedPreview)
	} else {
		prep.AssistantMsg.ProposalStatus = models.ProposalStatusNone
		_ = s.chatRepo.UpdateMessage(ctx, prep.AssistantMsg)
	}

	_ = safeEmit("done", map[string]any{
		"message_id":       prep.AssistantMsg.ID,
		"agent_session_id": turnRes.SessionID,
		"prompt_msg_id":    turnRes.PromptMsgID,
		"reused_session":   decision.ReuseSession && !turnRes.RebuiltSession,
		"rebuilt_session":  turnRes.RebuiltSession || !decision.ReuseSession,
		"proposal_items":   createdItems,
	})
}

func (s *ChatService) recordChatAgentUsage(
	ctx context.Context,
	prep *PreparedChatRefine,
	runAttemptID string,
	modelLabel string,
	res *agent.ChatTurnResult,
	latencyMs int64,
	turnErr error,
) {
	if s.govRepo == nil {
		return
	}
	status := "success"
	errCode := ""
	if turnErr != nil {
		status = "failed"
		errCode = "AGENT_RUN_FAILED"
		if errors.Is(turnErr, agent.ErrSecretBlocked) {
			errCode = "VERIFIER_BLOCKED"
		}
	}
	docID := prep.Doc.ID
	dtRevID := prep.CurrentRev.DocTypeRevisionID
	var usage agent.UsageSummary
	if res != nil {
		usage = res.Usage
	}
	if len(usage.StepDetails) > 0 {
		for _, st := range usage.StepDetails {
			if err := s.govRepo.RecordLLMUsage(ctx, &models.LLMUsageLog{
				DocumentID:         &docID,
				RepoID:             prep.Doc.RepoID,
				DocTypeSlug:        prep.Doc.DocTypeSlug,
				DocTypeRevisionID:  &dtRevID,
				SlotID:             prep.TargetSlot.SlotID,
				Engine:             models.EngineOpenCode,
				RunAttemptID:       runAttemptID,
				StepKey:            st.StepKey,
				Stage:              "chat_" + prep.Mode,
				ModelName:          modelLabel,
				PromptTokens:       st.PromptTokens,
				CachedPromptTokens: st.CachedPromptTokens,
				CompletionTokens:   st.CompletionTokens,
				LatencyMs:          latencyMs,
				Status:             status,
				ErrorCode:          errCode,
				OperatorID:         prep.OperatorID,
			}); err != nil {
				log.Printf("[%s] Chat Agent 观测用量写入失败: %v", config.ServiceName, err)
			}
		}
		return
	}
	_ = s.govRepo.RecordLLMUsage(ctx, &models.LLMUsageLog{
		DocumentID:         &docID,
		RepoID:             prep.Doc.RepoID,
		DocTypeSlug:        prep.Doc.DocTypeSlug,
		DocTypeRevisionID:  &dtRevID,
		SlotID:             prep.TargetSlot.SlotID,
		Engine:             models.EngineOpenCode,
		RunAttemptID:       runAttemptID,
		StepKey:            "summary",
		Stage:              "chat_" + prep.Mode,
		ModelName:          modelLabel,
		PromptTokens:       usage.PromptTokens,
		CachedPromptTokens: usage.CachedPromptTokens,
		CompletionTokens:   usage.CompletionTokens,
		LatencyMs:          latencyMs,
		Status:             status,
		ErrorCode:          errCode,
		OperatorID:         prep.OperatorID,
	})
}

func buildAllowedChatSlots(prep *PreparedChatRefine) map[string]agent.SlotPromptSpec {
	allowed := make(map[string]agent.SlotPromptSpec)
	if prep.ScopeType == models.ChatScopeSlot || prep.ScopeType == models.ChatScopeInline {
		if prep.TargetSlot.SlotID != "" && prep.TargetSlot.SlotID != globalChatSlotID {
			allowed[prep.TargetSlot.SlotID] = agent.SlotPromptSpec{
				SlotID:    prep.TargetSlot.SlotID,
				Title:     prep.TargetSlot.Title,
				Ownership: prep.TargetSlot.Ownership,
			}
		}
		return allowed
	}
	for _, sn := range prep.Sections {
		if sn.Ownership == models.OwnershipLocked {
			continue
		}
		allowed[sn.SlotID] = agent.SlotPromptSpec{
			SlotID:    sn.SlotID,
			Title:     sn.Title,
			Ownership: sn.Ownership,
		}
	}
	return allowed
}

func buildChatAgentPrompt(prep *PreparedChatRefine, allowed map[string]agent.SlotPromptSpec, includeDocContext bool) string {
	var sb strings.Builder
	sb.WriteString("安全红线：严禁在回答或修改提案中输出任何真实密码、私钥、API Key 或高熵凭据。\n")
	sb.WriteString("事实冲突仲裁：当前源码 > module > repo > group > subsystem > system。\n\n")
	if includeDocContext {
		sb.WriteString("## 当前文档最新章节内容\n")
		for _, sn := range prep.Sections {
			fmt.Fprintf(&sb, "### slot_id: %s — %s (ownership=%s)\n%s\n\n", sn.SlotID, sn.Title, sn.Ownership, strings.TrimSpace(sn.Markdown))
		}
		if len(prep.RefDocSnapshots) > 0 {
			sb.WriteString("## 生效参考文档摘要\n")
			sb.WriteString(buildRefDocsContextText(prep.RefDocSnapshots))
			sb.WriteString("\n")
		}
	}
	if len(prep.ReviewComments) > 0 {
		sb.WriteString("## 选中的审阅批注\n")
		for _, rc := range prep.ReviewComments {
			fmt.Fprintf(&sb, "- [#%d slot=%s] %s\n", rc.CommentNo, rc.SlotID, strings.TrimSpace(rc.Content))
		}
		sb.WriteString("\n")
	}
	if prep.InlineAnchor != nil && strings.TrimSpace(prep.InlineAnchor.Quote) != "" {
		fmt.Fprintf(&sb, "## 划词选区引文\n> %s\n\n", strings.TrimSpace(prep.InlineAnchor.Quote))
	}
	if prep.Mode == models.ChatModeAsk {
		sb.WriteString("当前为只读查证问答模式（Ask），请直接基于真实源码回答问题并引用文件路径与行区间，不要修改文档。\n")
	} else {
		slotList := make([]string, 0, len(allowed))
		for sid := range allowed {
			slotList = append(slotList, sid)
		}
		fmt.Fprintf(&sb, "当前为章节精修模式，可修改的非锁定槽位列表: %v。请输出合法 JSON: {\"slots\": {\"<slot_id>\": {\"markdown\": \"更新后的完整章节正文\", \"cited_anchors\": [{\"file_path\": \"...\", \"line_start\": 1, \"line_end\": 20}]}}}。\n", slotList)
	}
	sb.WriteString("\n用户指令：\n")
	sb.WriteString(strings.TrimSpace(prep.UserPrompt))
	return sb.String()
}

func extractProposedSlots(answerText string, allowed map[string]agent.SlotPromptSpec, targetSlotID string) map[string]agent.SlotOutput {
	if len(allowed) > 0 {
		if parsed, err := agent.ParseSlotBatchOutput(answerText, allowed); err == nil && len(parsed) > 0 {
			return parsed
		}
	}
	if targetSlotID != "" && targetSlotID != globalChatSlotID {
		if _, ok := allowed[targetSlotID]; ok && strings.TrimSpace(answerText) != "" {
			return map[string]agent.SlotOutput{
				targetSlotID: {SlotID: targetSlotID, Markdown: strings.TrimSpace(answerText)},
			}
		}
	}
	return nil
}
