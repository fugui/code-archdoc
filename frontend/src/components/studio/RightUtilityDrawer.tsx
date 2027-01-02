import React, { useMemo } from 'react';
import { Code2, History, ListChecks, Maximize2, MessageSquareText, Minimize2, X } from 'lucide-react';
import type {
  ChatIntentMode,
  DocumentDetailVO,
  ReviewCommentAnchor,
  ReviewCommentVO,
} from '../../types';
import { aggregateProposedContracts } from '../../utils/pregenUtils';
import ChatRefineTab from './ChatRefineTab';
import EvidenceSourceTab, { type EvidenceInspectRequest } from './EvidenceSourceTab';
import type { RefDocPreviewTarget } from './RefDocPreviewDrawer';
import type { ReviewDraftContext } from './ReviewBasketPanel';
import RevisionHistoryTab from './RevisionHistoryTab';

export type RightDrawerTab = 'evidence' | 'history' | 'chat';

export interface RightUtilityDrawerProps {
  activeTab: RightDrawerTab;
  doc: DocumentDetailVO | null;
  evidenceRequest: EvidenceInspectRequest | null;
  chatTargetSlotId?: string;
  chatSubTab?: 'basket' | 'chat';
  chatMode?: ChatIntentMode;
  chatInlineAnchor?: { slotId: string; anchor: ReviewCommentAnchor; nonce: number } | null;
  reviewComments?: ReviewCommentVO[];
  activeCommentId?: number | null;
  reviewDraftContext?: ReviewDraftContext | null;
  wideDrawer?: boolean;
  onToggleWide?: () => void;
  onChangeChatSubTab?: (sub: 'basket' | 'chat') => void;
  onClose: () => void;
  onRolledBack: (updatedDoc: DocumentDetailVO) => void;
  onReloadDocument: () => Promise<void>;
  onCommentsChanged?: () => Promise<void>;
  onSelectCommentOnCanvas?: (comment: ReviewCommentVO) => void;
  onClearDraftContext?: () => void;
  onAppliedProposal?: (appliedSlots: string[], commentIds: number[]) => void;
  onInspectRefDoc?: (target: RefDocPreviewTarget) => void;
  onJumpToSlot?: (slotId: string) => void;
}

function renderDrawerTitle(
  activeTab: RightDrawerTab,
  chatSubTab: 'basket' | 'chat' | undefined,
  openCount: number,
) {
  if (activeTab === 'evidence') {
    return (
      <>
        <Code2 size={14} />
        <span>源码证据溯源</span>
      </>
    );
  }
  if (activeTab === 'history') {
    return (
      <>
        <History size={14} />
        <span>修订历史与版本 Diff</span>
      </>
    );
  }
  if (chatSubTab === 'basket') {
    return (
      <>
        <ListChecks size={14} />
        <span>审阅批注篮{openCount > 0 ? ` (${openCount})` : ''}</span>
      </>
    );
  }
  return (
    <>
      <MessageSquareText size={14} />
      <span>AI 精修 &amp; 问答</span>
    </>
  );
}

export const RightUtilityDrawer: React.FC<RightUtilityDrawerProps> = ({
  activeTab,
  doc,
  evidenceRequest,
  chatTargetSlotId,
  chatSubTab,
  chatMode,
  chatInlineAnchor,
  reviewComments = [],
  activeCommentId,
  reviewDraftContext,
  wideDrawer = false,
  onToggleWide,
  onChangeChatSubTab,
  onClose,
  onRolledBack,
  onReloadDocument,
  onCommentsChanged,
  onSelectCommentOnCanvas,
  onClearDraftContext,
  onAppliedProposal,
  onInspectRefDoc,
  onJumpToSlot,
}) => {
  const openCount = reviewComments.filter((c) => c.status === 'open').length;
  const proposedContracts = useMemo(
    () =>
      doc
        ? aggregateProposedContracts(doc.sections, doc.viewing_revision.proposed_items)
        : [],
    [doc],
  );

  return (
    <aside className="code-archdoc-studio-right">
      <div className="code-archdoc-right-header">
        <div className="code-archdoc-right-title">
          {renderDrawerTitle(activeTab, chatSubTab, openCount)}
        </div>

        <div className="flex-center gap-xs">
          {onToggleWide && (
            <button
              type="button"
              className="btn btn-text btn-small"
              onClick={onToggleWide}
              title={wideDrawer ? '恢复标准抽屉宽度 (440px)' : '加宽至工作台宽屏视图 (680px)'}
              aria-label="切换右侧抽屉宽度"
            >
              {wideDrawer ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
            </button>
          )}
          <button
            type="button"
            className="btn btn-text btn-small"
            onClick={onClose}
            title="折叠右侧辅助面板"
            aria-label="折叠右侧面板"
          >
            <X size={15} />
          </button>
        </div>
      </div>

      <div className="code-archdoc-right-body">
        {activeTab === 'evidence' ? (
          <EvidenceSourceTab
            request={evidenceRequest}
            proposedContracts={proposedContracts}
            onJumpToSlot={onJumpToSlot}
          />
        ) : activeTab === 'chat' ? (
          doc ? (
            <ChatRefineTab
              doc={doc}
              initialSlotId={chatTargetSlotId}
              initialSubTab={chatSubTab}
              initialMode={chatMode}
              initialInlineAnchor={chatInlineAnchor}
              reviewComments={reviewComments}
              activeCommentId={activeCommentId}
              draftContext={reviewDraftContext}
              onChangeSubTab={onChangeChatSubTab}
              onCommentsChanged={onCommentsChanged}
              onSelectCommentOnCanvas={onSelectCommentOnCanvas}
              onClearDraftContext={onClearDraftContext}
              onAppliedProposal={onAppliedProposal}
              onDocumentUpdated={onRolledBack}
              onReloadDocument={onReloadDocument}
              onInspectRefDoc={onInspectRefDoc}
            />
          ) : null
        ) : doc ? (
          <RevisionHistoryTab doc={doc} onRolledBack={onRolledBack} />
        ) : null}
      </div>
    </aside>
  );
};

export default RightUtilityDrawer;
