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

	// ADR-16 D-2 第 2→3 段接力：若 ChatSession 尚未绑定 AgentSessionID，自动从最新生成/增量刷新 GenTask 回填温会话种子
	if strings.TrimSpace(prep.Session.AgentSessionID) == "" && s.taskRepo != nil && prep.CurrentRev != nil &&
		(prep.CurrentRev.Source == models.RevSourceAIGenerate || prep.CurrentRev.Source == models.RevSourceIncrementalRefresh) &&
		prep.CurrentRev.SourceRefID != nil && *prep.CurrentRev.SourceRefID > 0 {
		if srcTask, _, tErr := s.taskRepo.GetTaskWithSlots(ctx, *prep.CurrentRev.SourceRefID); tErr == nil && srcTask != nil {
			if srcTask.TriggeredBy == prep.OperatorID && strings.TrimSpace(srcTask.AgentSessionID) != "" && srcTask.InstanceGen > 0 {
				seedRefDigest := ComputeRefDocsDigest(unmarshalTaskRefDocSnapshots(srcTask.ReferenceDocSnapshotJSON))
				prep.Session.InstanceGen = srcTask.InstanceGen
				prep.Session.AgentSessionID = strings.TrimSpace(srcTask.AgentSessionID)
				prep.Session.BaseCommitSHA = prep.CurrentRev.CommitSHA
				prep.Session.RefDocsDigest = seedRefDigest
				_ = s.chatRepo.UpdateSessionFields(ctx, prep.Session.ID, map[string]any{
					"instance_gen":     prep.Session.InstanceGen,
					"agent_session_id": prep.Session.AgentSessionID,
					"base_commit_sha":  prep.Session.BaseCommitSHA,
					"ref_docs_digest":  prep.Session.RefDocsDigest,
				})
			}
		}
	}

	decision := DecideChatSessionHandoff(
		prep.Session, hc.InstanceGen, prep.OperatorID, prep.CurrentRev.CommitSHA, refDocsDigest,
		prep.CurrentRev.RevisionNo, lastBaseRevNo, prep.Sections, prep.TargetSlot.SlotID,
	)

	workDir := prep.ScopeRoot
	var cleanupView func()
	if s.snapSvc != nil && prep.Doc.RepoID > 0 {
		releaseRepoLease := s.snapSvc.AcquireRepoLease(prep.Doc.RepoID)
		defer releaseRepoLease()
	}
	if s.snapSvc != nil && s.masterRepo != nil {
		if repo, rErr := s.masterRepo.GetRepository(ctx, prep.Doc.RepoID); rErr == nil && repo != nil {
			if repoRoot, commitSHA, sErr := s.snapSvc.EnsureSandboxSynced(ctx, repo, prep.Doc.RefName); sErr == nil {
				var lockErr error
				if s.snapSvc.IsSharedCodesMode() {
					vDir, cleanFn, vErr := s.snapSvc.ExportReadOnlySubmoduleView(ctx, prep.Doc.RepoID, repoRoot, commitSHA, prep.Doc.Subdirectory)
					if vErr != nil {
						lockErr = vErr
					} else {
						workDir = vDir
						cleanupView = cleanFn
					}
				} else {
					lockErr = s.snapSvc.WithRepoReadLock(prep.Doc.RepoID, func() error {
						vDir, cleanFn, vErr := s.snapSvc.ExportReadOnlySubmoduleView(ctx, prep.Doc.RepoID, repoRoot, commitSHA, prep.Doc.Subdirectory)
						if vErr != nil {
							return vErr
						}
						workDir = vDir
						cleanupView = cleanFn
						return nil
					})
				}
				if lockErr != nil {
					log.Printf("[%s] Canvas Studio 导出子模块只读视图失败 (repo=%d, subdir=%q): %v",
						config.ServiceName, prep.Doc.RepoID, prep.Doc.Subdirectory, lockErr)
				}
			} else {
				log.Printf("[%s] Canvas Studio 同步沙箱仓库失败 (repo=%d, ref=%q): %v",
					config.ServiceName, prep.Doc.RepoID, prep.Doc.RefName, sErr)
			}
		}
	}
	if cleanupView != nil {
		defer cleanupView()
	}

	modelRef := prep.AgentModelRef
	if modelRef.OpenCodeModel == "" && modelRef.ModelID == "" && modelRef.Label == "" {
		modelRef = agent.ModelRef{
			ProviderID: "archdoc_ep",
			ModelID:    strings.TrimSpace(prep.Endpoint.ModelName),
			BaseURL:    strings.TrimSpace(prep.Endpoint.BaseURL),
			APIKey:     prep.Endpoint.APIKey,
			Label:      truncateRunes("[opencode] "+prep.ModelName, 128),
		}
	}

	var (
		refDir        string
		exportedPaths map[uint]string
	)
	if s.refDocSvc != nil && len(prep.RefDocSnapshots) > 0 {
		dir, paths, rErr := s.refDocSvc.ExportReadOnlyRefView(prep.RefDocSnapshots)
		if rErr != nil {
			log.Printf("[%s] Canvas Studio 导出只读参考文档视图失败（降级为元数据提示）: %v", config.ServiceName, rErr)
		} else {
			refDir = dir
			exportedPaths = paths
		}
	}

	if decision.ReuseSession && strings.TrimSpace(prep.Session.AgentSessionID) != "" {
		if probeErr := s.agentRunner.ProbeSession(ctx, prep.Session.AgentSessionID, workDir); probeErr != nil {
			decision.ReuseSession = false
			decision.RebuildReason = "probe_failed"
			decision.NeedBaselineAlignment = false
			decision.BaselineAlignmentPrompt = ""
		}
	}

	allowedSlots := buildAllowedChatSlots(prep)
	promptText := buildChatAgentPrompt(prep, allowedSlots, !decision.ReuseSession, refDir, exportedPaths)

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

	// 初始化 Gate 4 凭据脱敏扫描器（含跨 SSE 分片滑动窗口检测，强制不可关闭）
	redactor := s.redactor
	if redactor == nil {
		redactor = security.NewSecretRedactor()
	}
	streamScanner := verifier.NewStreamSecretScanner(redactor)
	var (
		streamBlocked  bool
		streamFindings []verifier.SecretFinding
		toolRound      int
		emittedDelta   bool
	)

	stagePayload := map[string]any{"stage": "refining_slot"}
	if prep.TargetSlot.SlotID != "" {
		stagePayload["slot_id"] = prep.TargetSlot.SlotID
	}
	if prep.Mode == models.ChatModeAsk {
		stagePayload["stage"] = "answering"
	}
	_ = safeEmit("stage", stagePayload)

	turnRes, turnErr := s.agentRunner.SendChatTurn(ctx, agent.ChatTurnRequest{
		SessionID:               reuseID,
		InstanceGen:             reuseGen,
		RunAttemptID:            runAttemptID,
		BaseRevisionNo:          prep.CurrentRev.RevisionNo,
		WorkDir:                 workDir,
		RefDir:                  refDir,
		Model:                   modelRef,
		Prompt:                  promptText,
		BaselineAlignmentPrompt: decision.BaselineAlignmentPrompt,
		TaskTimeout:             taskTimeout,
		IdleTimeout:             idleTimeout,
	}, func(ev agent.AgentEvent) {
		switch ev.Type {
		case "delta":
			// Ask 只读模式实时透传自然语言增量；经 StreamSecretScanner 跨分片扫描，命中即中断并禁止外泄
			if prep.Mode == models.ChatModeAsk && ev.DeltaText != "" && !streamBlocked {
				if findings := streamScanner.Feed(ev.DeltaText); len(findings) > 0 {
					streamBlocked = true
					streamFindings = append(streamFindings, findings...)
					if ev.SessionID != "" {
						_ = s.agentRunner.Interrupt(ctx, ev.SessionID)
					}
					return
				}
				emittedDelta = true
				_ = safeEmit("delta", map[string]any{"text": ev.DeltaText})
			}
		case "tool":
			toolRound++
			_ = safeEmit("tool_call", map[string]any{
				"round":       toolRound,
				"tool_name":   ev.ToolName,
				"summary":     ev.Summary,
				"is_error":    false,
				"duration_ms": 0,
			})
		}
	})

	if prep.Mode == models.ChatModeAsk && !streamBlocked {
		if findings := streamScanner.Flush(); len(findings) > 0 {
			streamBlocked = true
			streamFindings = append(streamFindings, findings...)
		}
	}

	latencyMs := time.Since(started).Milliseconds()
	if streamBlocked && turnErr == nil {
		turnErr = agent.ErrSecretBlocked
	}
	s.recordChatAgentUsage(ctx, prep, runAttemptID, modelRef.Label, turnRes, latencyMs, turnErr)

	if streamBlocked {
		s.cleanupAbortedRefine(prep, "VERIFIER_BLOCKED")
		_ = safeEmit("error", map[string]any{
			"code":     "VERIFIER_BLOCKED",
			"message":  "流式输出命中 Gate 4 明文凭据硬阻断，已拦截展示与落库",
			"findings": streamFindings,
		})
		return
	}

	if turnErr != nil {
		code := "AGENT_RUN_FAILED"
		if errors.Is(turnErr, agent.ErrSecretBlocked) {
			code = "VERIFIER_BLOCKED"
		} else if errors.Is(turnErr, agent.ErrInterrupted) || ctx.Err() != nil {
			code = "CLIENT_DISCONNECTED"
		}
		s.cleanupAbortedRefine(prep, code)
		_ = safeEmit("error", map[string]any{"code": code, "message": turnErr.Error()})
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
	if findings := verifier.ScanChannelText(redactor, "chat_answer", turnRes.AnswerText); len(findings) > 0 {
		s.cleanupAbortedRefine(prep, "VERIFIER_BLOCKED")
		_ = safeEmit("error", map[string]any{
			"code":     "VERIFIER_BLOCKED",
			"message":  "助手输出命中 Gate 4 明文凭据硬阻断，已拦截落库与展示",
			"findings": findings,
		})
		return
	}

	prep.AssistantMsg.Content = turnRes.AnswerText
	prep.AssistantMsg.PromptMsgID = turnRes.PromptMsgID
	prep.AssistantMsg.ModelName = modelRef.Label

	if prep.Mode == models.ChatModeAsk {
		if !emittedDelta && strings.TrimSpace(turnRes.AnswerText) != "" {
			_ = safeEmit("delta", map[string]any{"text": turnRes.AnswerText})
		}
		prep.AssistantMsg.ProposalStatus = models.ProposalStatusNone
		_ = s.chatRepo.UpdateMessage(ctx, prep.AssistantMsg)
		_ = safeEmit("done", map[string]any{
			"message_id":           prep.AssistantMsg.ID,
			"prompt_tokens":        turnRes.Usage.PromptTokens,
			"cached_prompt_tokens": turnRes.Usage.CachedPromptTokens,
			"completion_tokens":    turnRes.Usage.CompletionTokens,
			"latency_ms":           latencyMs,
			"agent_session_id":     turnRes.SessionID,
			"prompt_msg_id":        turnRes.PromptMsgID,
			"reused_session":       decision.ReuseSession && !turnRes.RebuiltSession,
			"rebuilt_session":      turnRes.RebuiltSession || !decision.ReuseSession,
		})
		return
	}

	// Refine 写模式：解析单/多槽位修改提案、执行 Gate 4 + Mermaid 预检并落库 ProposalItem
	replyText, proposedBySlot := extractProposedSlotsWithReply(turnRes.AnswerText, allowedSlots, prep.TargetSlot.SlotID)
	if len(proposedBySlot) == 0 {
		advisory := strings.TrimSpace(replyText)
		if advisory == "" {
			advisory = strings.TrimSpace(turnRes.AnswerText)
		}
		if prep.ScopeType == models.ChatScopeReviewBatch || prep.ScopeType == models.ChatScopeGlobal {
			_ = safeEmit("plan", map[string]any{
				"intent":               "advisory_locked_only",
				"summary":              advisory,
				"target_slots":         []any{},
				"skipped_locked_slots": []any{},
			})
		}
		if advisory != "" {
			_ = safeEmit("delta", map[string]any{"text": advisory})
			prep.AssistantMsg.Content = advisory
		}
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
	activeRefSpecs := snapshotsToVerifierSpecs(prep.RefDocSnapshots)
	histRefSpecs := extractHistoricalRefDocSpecs(prep.SectionEvs)

	var createdItems []ChatProposalItemVO
	var affectedSlots []string
	var addressedCommentIDs []uint
	var firstBefore, firstAfter, firstDiff string
	var combinedPreview ChatVerifierPreviewVO
	combinedPreview.CanApprove = true
	combinedPreview.Issues = []ChatVerifierIssueVO{}

	// 按章节顺序输出，确保确定性
	orderedSlots := make([]string, 0, len(proposedBySlot))
	for _, sn := range prep.Sections {
		if _, ok := proposedBySlot[sn.SlotID]; ok {
			orderedSlots = append(orderedSlots, sn.SlotID)
		}
	}

	for _, slotID := range orderedSlots {
		out := proposedBySlot[slotID]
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

		// 拆分代码引用与参考文档引用，并执行确定性参考文档对齐
		var codeCands []verifier.CitedAnchorCandidate
		var refCands []verifier.CitedAnchorCandidate
		for _, c := range out.CitedAnchors {
			if strings.EqualFold(strings.TrimSpace(c.Scope), "ref_doc") || strings.EqualFold(strings.TrimSpace(c.SymbolKind), "ref_doc") || strings.HasPrefix(strings.TrimSpace(c.FilePath), "ref_doc:") {
				refCands = append(refCands, verifier.CitedAnchorCandidate{
					Scope:      "ref_doc",
					FilePath:   c.FilePath,
					FQSymbol:   c.FQSymbol,
					SymbolKind: "ref_doc",
				})
			} else {
				codeCands = append(codeCands, c)
			}
		}
		var modelRefCits []models.RefDocCitation
		if len(refCands) > 0 {
			alignedRefs, _ := verifier.AlignRefDocCandidates(activeRefSpecs, histRefSpecs, slotID, refCands)
			for _, rc := range alignedRefs {
				modelRefCits = append(modelRefCits, models.RefDocCitation{
					DocID:        rc.DocID,
					DocTitle:     rc.DocTitle,
					VersionNo:    rc.VersionNo,
					SectionID:    rc.SectionID,
					SectionTitle: rc.SectionTitle,
					ScopeLevel:   rc.ScopeLevel,
					Stale:        rc.Stale,
				})
			}
		}

		slotCommentIDs := filterCommentIDsForSlot(prep.ReviewComments, prep.CommentIDs, slotID)
		for _, cid := range slotCommentIDs {
			addressedCommentIDs = appendUniqueID(addressedCommentIDs, cid)
		}

		previewJSON, _ := json.Marshal(itemPreview)
		anchorsJSON, _ := json.Marshal(candidatesToEvidenceAnchors(codeCands))
		refCitsJSON, _ := json.Marshal(modelRefCits)
		cidsJSON, _ := json.Marshal(slotCommentIDs)

		item := &models.ChatProposalItem{
			MessageID:               prep.AssistantMsg.ID,
			DocumentID:              prep.Doc.ID,
			SlotID:                  slotID,
			BaseRevisionNo:          prep.CurrentRev.RevisionNo,
			ProposedBeforeMD:        sn.Markdown,
			ProposedAfterMD:         afterMD,
			UnifiedDiff:             udiff,
			CitedAnchorsJSON:        datatypes.JSON(anchorsJSON),
			RefCitationsJSON:        datatypes.JSON(refCitsJSON),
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
		vo := toChatProposalItemVO(*item, sn.Title)
		createdItems = append(createdItems, vo)
	}

	if len(createdItems) > 0 {
		humanReply := strings.TrimSpace(replyText)
		if humanReply == "" {
			humanReply = fmt.Sprintf("已为 %d 个章节生成精修提案，请在下方差异卡片中审阅并采纳。", len(createdItems))
		}
		_ = safeEmit("delta", map[string]any{"text": humanReply})
		prep.AssistantMsg.Content = humanReply

		if supersededCids, sErr := s.chatRepo.SupersedePendingProposalsBySlots(ctx, prep.Doc.ID, affectedSlots, prep.AssistantMsg.ID); sErr == nil && len(supersededCids) > 0 && s.reviewRepo != nil {
			_ = s.reviewRepo.RevertProposedByCommentIDs(ctx, prep.Doc.ID, supersededCids)
		}
		if len(addressedCommentIDs) > 0 && s.reviewRepo != nil {
			_ = s.reviewRepo.MarkProposed(ctx, prep.Doc.ID, addressedCommentIDs, prep.AssistantMsg.ID)
		}
		prep.AssistantMsg.ProposedBeforeMD = firstBefore
		prep.AssistantMsg.ProposedAfterMD = firstAfter
		prep.AssistantMsg.UnifiedDiff = firstDiff
		prep.AssistantMsg.ProposalStatus = models.ProposalStatusPending
		if pJSON, err := json.Marshal(combinedPreview); err == nil {
			prep.AssistantMsg.VerifierPreviewJSON = datatypes.JSON(pJSON)
		}
		_ = s.chatRepo.UpdateMessage(ctx, prep.AssistantMsg)

		for _, vo := range createdItems {
			_ = safeEmit("proposal_item", vo)
		}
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
		advisory := strings.TrimSpace(replyText)
		if advisory == "" {
			advisory = "未生成可编辑章节的新差异提案。"
		}
		if prep.ScopeType == models.ChatScopeReviewBatch || prep.ScopeType == models.ChatScopeGlobal {
			_ = safeEmit("plan", map[string]any{
				"intent":               "advisory_locked_only",
				"summary":              advisory,
				"target_slots":         []any{},
				"skipped_locked_slots": []any{},
			})
		}
		_ = safeEmit("delta", map[string]any{"text": advisory})
		prep.AssistantMsg.Content = advisory
		prep.AssistantMsg.ProposalStatus = models.ProposalStatusNone
		_ = s.chatRepo.UpdateMessage(ctx, prep.AssistantMsg)
	}

	_ = safeEmit("done", map[string]any{
		"message_id":           prep.AssistantMsg.ID,
		"prompt_tokens":        turnRes.Usage.PromptTokens,
		"cached_prompt_tokens": turnRes.Usage.CachedPromptTokens,
		"completion_tokens":    turnRes.Usage.CompletionTokens,
		"latency_ms":           latencyMs,
		"agent_session_id":     turnRes.SessionID,
		"prompt_msg_id":        turnRes.PromptMsgID,
		"reused_session":       decision.ReuseSession && !turnRes.RebuiltSession,
		"rebuilt_session":      turnRes.RebuiltSession || !decision.ReuseSession,
		"proposal_items":       createdItems,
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
	stage := "chat_refine"
	if prep.Mode == models.ChatModeAsk {
		stage = "chat_ask"
	}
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
				Stage:              stage,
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
		Stage:              stage,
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
	var commentSlotFilter map[string]bool
	if prep.ScopeType == models.ChatScopeReviewBatch && len(prep.ReviewComments) > 0 {
		hasGlobal := false
		commentSlotFilter = make(map[string]bool, len(prep.ReviewComments))
		for _, c := range prep.ReviewComments {
			if c.SlotID == "" || c.SlotID == globalChatSlotID {
				hasGlobal = true
				break
			}
			commentSlotFilter[c.SlotID] = true
		}
		if hasGlobal {
			commentSlotFilter = nil
		}
	}
	for _, sn := range prep.Sections {
		if sn.Ownership == models.OwnershipLocked {
			continue
		}
		if commentSlotFilter != nil && !commentSlotFilter[sn.SlotID] {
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

func buildChatAgentPrompt(
	prep *PreparedChatRefine,
	allowed map[string]agent.SlotPromptSpec,
	includeDocContext bool,
	refDir string,
	exportedPaths map[uint]string,
) string {
	var sb strings.Builder
	sb.WriteString("安全红线：严禁在回答或修改提案中输出任何真实密码、私钥、API Key 或高熵凭据。\n")
	sb.WriteString("事实冲突仲裁：当前源码 > module > repo > group > subsystem > system。\n\n")
	if includeDocContext {
		sb.WriteString("## 当前文档最新章节内容\n")
		for _, sn := range prep.Sections {
			fmt.Fprintf(&sb, "### slot_id: %s — %s (ownership=%s)\n%s\n\n", sn.SlotID, sn.Title, sn.Ownership, strings.TrimSpace(sn.Markdown))
		}
		if refCtx := buildAgentRefDocsContext(prep.RefDocSnapshots, refDir, exportedPaths); refCtx != "" {
			sb.WriteString("## 生效参考文档\n")
			sb.WriteString(refCtx)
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
		fmt.Fprintf(&sb, "当前为章节精修模式，可修改的非锁定槽位列表: %v。请输出合法 JSON: {\"reply\": \"简洁说明本次修订要点\", \"slots\": {\"<slot_id>\": {\"markdown\": \"更新后的完整章节正文\", \"cited_anchors\": [{\"file_path\": \"...\", \"line_start\": 1, \"line_end\": 20}]}}}。\n", slotList)
		if prep.CurrentRev != nil && models.NormalizeIntentKind(prep.CurrentRev.IntentKind) == models.IntentKindFeatureDesign {
			sb.WriteString("注意：当前文档定位为「新特性 / 变更设计（feature_design）」；已有源码须锚定真实文件与行号，尚不存在的拟新增文件/符号请在 cited_anchors 中声明 scope: \"proposed\" 并在正文反引号旁保留 [拟新增] 标记。\n")
		}
	}
	sb.WriteString("\n用户指令：\n")
	sb.WriteString(strings.TrimSpace(prep.UserPrompt))
	return sb.String()
}

func extractProposedSlotsWithReply(answerText string, allowed map[string]agent.SlotPromptSpec, targetSlotID string) (string, map[string]agent.SlotOutput) {
	trimmed := strings.TrimSpace(answerText)
	replyText := ""
	hasSlotsEnvelope := false

	// 尝试从 JSON 外壳提取可选 reply / summary 字段
	var envelope struct {
		Reply   string          `json:"reply"`
		Summary string          `json:"summary"`
		Slots   json.RawMessage `json:"slots"`
	}
	jsonCandidate := extractJSONBlock(trimmed)
	if jsonCandidate != "" && json.Unmarshal([]byte(jsonCandidate), &envelope) == nil {
		if strings.TrimSpace(envelope.Reply) != "" {
			replyText = strings.TrimSpace(envelope.Reply)
		} else if strings.TrimSpace(envelope.Summary) != "" {
			replyText = strings.TrimSpace(envelope.Summary)
		}
		if len(envelope.Slots) > 0 {
			hasSlotsEnvelope = true
		}
	}

	if len(allowed) > 0 {
		if parsed, err := agent.ParseSlotBatchOutput(trimmed, allowed); err == nil && len(parsed) > 0 {
			return replyText, parsed
		}
	}
	// 若明确返回了 JSON {"slots": {}}（例如全锁定章建议），不再将其包装为正文提案
	if hasSlotsEnvelope {
		return replyText, nil
	}
	if targetSlotID != "" && targetSlotID != globalChatSlotID {
		if _, ok := allowed[targetSlotID]; ok && trimmed != "" {
			return replyText, map[string]agent.SlotOutput{
				targetSlotID: {SlotID: targetSlotID, Markdown: trimmed},
			}
		}
	}
	return replyText, nil
}

func extractJSONBlock(raw string) string {
	start := strings.IndexByte(raw, '{')
	end := strings.LastIndexByte(raw, '}')
	if start >= 0 && end > start {
		return raw[start : end+1]
	}
	return ""
}

func filterCommentIDsForSlot(comments []models.ReviewComment, fallbackIDs []uint, slotID string) []uint {
	if len(comments) == 0 {
		return append([]uint(nil), fallbackIDs...)
	}
	var out []uint
	for _, c := range comments {
		if c.SlotID == slotID || c.SlotID == "" || c.SlotID == globalChatSlotID {
			out = appendUniqueID(out, c.ID)
		}
	}
	return out
}
