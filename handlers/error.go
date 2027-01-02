package handlers

import "github.com/gin-gonic/gin"

// 阶段三冻结机器可读错误码常量表（01-http-api-contract.md §1.4）
const (
	ErrCodeInvalidParam            = "INVALID_PARAM"
	ErrCodeInvalidSubdir           = "INVALID_SUBDIR"
	ErrCodeInvalidSlug             = "INVALID_SLUG"
	ErrCodeDocTypeInactive         = "DOC_TYPE_INACTIVE"
	ErrCodeEngineUnavailable       = "ENGINE_UNAVAILABLE"
	ErrCodeUnauthorized            = "UNAUTHORIZED"
	ErrCodeForbidden               = "FORBIDDEN"
	ErrCodeDraftAccessDenied       = "DRAFT_ACCESS_DENIED"
	ErrCodePathEscape              = "PATH_ESCAPE"
	ErrCodeNotFound                = "NOT_FOUND"
	ErrCodeConflict                = "CONFLICT"
	ErrCodeMigrationConflict       = "MIGRATION_CONFLICT"
	ErrCodeDocTypeInUse            = "DOC_TYPE_IN_USE"
	ErrCodeOptimisticLockConflict  = "OPTIMISTIC_LOCK_CONFLICT"
	ErrCodeVerifierBlocked         = "VERIFIER_BLOCKED"
	ErrCodeQueueFull               = "QUEUE_FULL"
	ErrCodeRemoteBranchFetchFailed = "REMOTE_BRANCH_FETCH_FAILED"
	ErrCodeInternalError           = "INTERNAL_ERROR"

	// ADR-10 / ADR-11 架构参考文档错误码
	ErrCodeHomeBindingProtected  = "HOME_BINDING_PROTECTED"
	ErrCodeVersionConflict       = "VERSION_CONFLICT"
	ErrCodeAlreadyBound          = "ALREADY_BOUND"
	ErrCodePayloadTooLarge       = "PAYLOAD_TOO_LARGE"
	ErrCodeInlineBase64Image     = "INLINE_BASE64_IMAGE"
	ErrCodeSecretDetected        = "SECRET_DETECTED"
	ErrCodeSecretConfirmRequired = "SECRET_CONFIRM_REQUIRED"

	// ADR-12 Phase 1（M18）作用域文档仓与双轨凭据错误码
	ErrCodeDocRepoNotConfigured = "DOC_REPO_NOT_CONFIGURED"
	ErrCodeGitAuthNotConfigured = "GIT_AUTH_NOT_CONFIGURED"
	ErrCodeGitProviderError     = "GIT_PROVIDER_ERROR"

	// ADR-16（M20）文档生成前置交互对齐与引导式设计起草错误码
	ErrCodeInvalidTaskParam        = "INVALID_TASK_PARAM"
	ErrCodeInvalidPreGenParam      = "INVALID_PREGEN_PARAM"
	ErrCodePreGenSecretBlocked     = "PREGEN_SECRET_BLOCKED"
	ErrCodePreGenBusyConflict      = "PREGEN_BUSY_CONFLICT"
	ErrCodePreGenMaxRoundsExceeded = "PREGEN_MAX_ROUNDS_EXCEEDED"
)

// WriteError 输出统一机器可读错误响应（向后兼容 error 字段并附带 code 与可选 details）。
func WriteError(c *gin.Context, status int, code, msg string, details any) {
	payload := gin.H{
		"error": msg,
		"code":  code,
	}
	if details != nil {
		payload["details"] = details
	}
	c.JSON(status, payload)
}
