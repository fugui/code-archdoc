package gitprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	// ErrCodeNoWritePermission CodeHub 无目标仓库写权限业务错误码 (HTTP 403)。
	ErrCodeNoWritePermission = "CH.00401008"
	// ErrCodeInvalidParam CodeHub 参数校验失败业务错误码 (HTTP 400)。
	ErrCodeInvalidParam = "CH.00401999"
	// ErrCodeAlreadyExists CodeHub 资源/规则已存在冲突业务错误码 (HTTP 409)。
	ErrCodeAlreadyExists = "CH.00404001"
)

// APIError 封装 CodeArts / GitLab v4 API 返回的错误状态与业务错误码。
type APIError struct {
	HTTPStatus int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("codearts API error (status=%d, code=%s): %s", e.HTTPStatus, e.Code, e.Message)
	}
	return fmt.Sprintf("codearts API error (status=%d): %s", e.HTTPStatus, e.Message)
}

// IsAuthDenied 判断错误是否为 401/403 或 CodeHub CH.00401008 鉴权拒绝。
func IsAuthDenied(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.HTTPStatus == http.StatusUnauthorized ||
			apiErr.HTTPStatus == http.StatusForbidden ||
			strings.EqualFold(strings.TrimSpace(apiErr.Code), ErrCodeNoWritePermission)
	}
	return false
}

// CommitAction 描述单次 GitLab Commits API 原子操作中的单个文件变更。
type CommitAction struct {
	Action   string `json:"action"` // create | update | delete
	FilePath string `json:"file_path"`
	Content  string `json:"content,omitempty"`
}

// CommitRequest 描述多文件原子提交请求。
type CommitRequest struct {
	Branch             string         `json:"branch"`
	StartBranch        string         `json:"start_branch,omitempty"`
	CommitMessage      string         `json:"commit_message"`
	Actions            []CommitAction `json:"actions"`
	AllowProtectedPush bool           `json:"-"` // 默认 false：严禁机器人直推 main/master
}

// CommitResult 返回原子提交结果。
type CommitResult struct {
	ID      string `json:"id"`
	ShortID string `json:"short_id"`
	WebURL  string `json:"web_url"`
	Message string `json:"message"`
}

// MergeRequest 描述 CodeArts / GitLab Merge Request 核心字段。
type MergeRequest struct {
	ID           string `json:"id"`
	IID          int64  `json:"iid"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	State        string `json:"state"`
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	WebURL       string `json:"web_url"`
}

// UpsertMRRequest 描述幂等创建或更新 Merge Request 参数。
type UpsertMRRequest struct {
	SourceBranch       string
	TargetBranch       string
	Title              string
	Description        string
	RemoveSourceBranch bool
}

// MRNote 描述 Merge Request 评论响应。
type MRNote struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
}

// Provider 抽象 Git 托管平台 API（当前由 CodeArtsClient 实现，零 DB/Gin 依赖）。
type Provider interface {
	EnsureBranch(ctx context.Context, projectID, branchName, ref string) error
	CommitFiles(ctx context.Context, projectID string, req CommitRequest) (*CommitResult, error)
	ListOpenMergeRequests(ctx context.Context, projectID, sourceBranch, targetBranch string) ([]MergeRequest, error)
	CreateOrUpdateMergeRequest(ctx context.Context, projectID string, req UpsertMRRequest) (*MergeRequest, bool, error)
	PostMergeRequestNote(ctx context.Context, projectID string, mrIID int64, body string) (*MRNote, error)
	ListMergeRequestChangedFiles(ctx context.Context, projectID string, mrIID int64) ([]string, error)
}
