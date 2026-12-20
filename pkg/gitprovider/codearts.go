package gitprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// CodeArtsConfig 配置内网 CodeArts（基于 GitLab v4 自研版）客户端。
type CodeArtsConfig struct {
	BaseURL      string            // 如 https://codearts.internal 或 https://codearts.internal/api/v4
	Token        string            // PRIVATE-TOKEN（严禁写入日志或错误字符串）
	ExtraHeaders map[string]string // 可选附加头（兼容代理网关）
	Timeout      time.Duration     // 默认 30s
	HTTPClient   *http.Client
}

// CodeArtsClient 兼容原生 GitLab v4 与 CodeArts CodeHub 响应格式（参考 code-pipeline/services/clients/codehub/）。
type CodeArtsClient struct {
	baseURL      string
	token        string
	extraHeaders map[string]string
	httpClient   *http.Client
}

// NewCodeArtsClient 构造 CodeArts GitLab v4 API 客户端。
func NewCodeArtsClient(cfg CodeArtsConfig) (*CodeArtsClient, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("codearts base_url 不能为空")
	}
	if !strings.HasSuffix(base, "/api/v4") && !strings.HasSuffix(base, "/api/v1") {
		base += "/api/v4"
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	headers := make(map[string]string, len(cfg.ExtraHeaders))
	for k, v := range cfg.ExtraHeaders {
		headers[k] = v
	}
	return &CodeArtsClient{
		baseURL:      base,
		token:        strings.TrimSpace(cfg.Token),
		extraHeaders: headers,
		httpClient:   client,
	}, nil
}

func isProtectedDefaultBranch(branch string) bool {
	b := strings.ToLower(strings.TrimSpace(branch))
	return b == "main" || b == "master"
}

// EnsureBranch 确保指定分支存在；若分支已存在则幂等返回 nil。
func (c *CodeArtsClient) EnsureBranch(ctx context.Context, projectID, branchName, ref string) error {
	pid := url.PathEscape(strings.TrimSpace(projectID))
	branch := strings.TrimSpace(branchName)
	if pid == "" || branch == "" {
		return fmt.Errorf("projectID 与 branchName 不能为空")
	}
	if strings.TrimSpace(ref) == "" {
		ref = "main"
	}
	endpoint := fmt.Sprintf("%s/projects/%s/repository/branches?branch=%s&ref=%s",
		c.baseURL, pid, url.QueryEscape(branch), url.QueryEscape(strings.TrimSpace(ref)))
	_, status, err := c.doJSON(ctx, http.MethodPost, endpoint, nil, []int{http.StatusCreated, http.StatusOK, http.StatusBadRequest, http.StatusConflict})
	if err != nil {
		return err
	}
	if status == http.StatusBadRequest || status == http.StatusConflict {
		// 分支已存在视为幂等成功
		return nil
	}
	return nil
}

// CommitFiles 调用 POST /projects/:id/repository/commits 执行多文件原子提交。
// 默认拒绝直接写入 main/master 保护分支。
func (c *CodeArtsClient) CommitFiles(ctx context.Context, projectID string, req CommitRequest) (*CommitResult, error) {
	pid := url.PathEscape(strings.TrimSpace(projectID))
	if pid == "" {
		return nil, fmt.Errorf("projectID 不能为空")
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		return nil, fmt.Errorf("commit 目标分支不能为空")
	}
	if !req.AllowProtectedPush && isProtectedDefaultBranch(branch) {
		return nil, fmt.Errorf("安全护栏：禁止机器人直接向保护分支 %q 提交代码，请使用独立分支或 archdoc/* 前缀", branch)
	}
	if len(req.Actions) == 0 {
		return nil, fmt.Errorf("commit actions 不能为空")
	}
	endpoint := fmt.Sprintf("%s/projects/%s/repository/commits", c.baseURL, pid)
	body, _, err := c.doJSON(ctx, http.MethodPost, endpoint, req, []int{http.StatusCreated, http.StatusOK})
	if err != nil {
		return nil, err
	}
	var out CommitResult
	if err := unmarshalMaybeWrapped(body, &out); err != nil {
		return nil, fmt.Errorf("解析 commit 响应失败: %w", err)
	}
	return &out, nil
}

type rawMR struct {
	ID                any    `json:"id"`
	IID               int64  `json:"iid"`
	Title             string `json:"title"`
	Description       string `json:"description"`
	State             string `json:"state"`
	SourceBranch      string `json:"source_branch"`
	SourceBranchCamel string `json:"sourceBranch"`
	TargetBranch      string `json:"target_branch"`
	TargetBranchCamel string `json:"targetBranch"`
	WebURL            string `json:"web_url"`
	WebURLCamel       string `json:"webUrl"`
}

func (r rawMR) toDomain() MergeRequest {
	src := r.SourceBranch
	if src == "" {
		src = r.SourceBranchCamel
	}
	tgt := r.TargetBranch
	if tgt == "" {
		tgt = r.TargetBranchCamel
	}
	web := r.WebURL
	if web == "" {
		web = r.WebURLCamel
	}
	idStr := ""
	switch v := r.ID.(type) {
	case string:
		idStr = v
	case float64:
		idStr = strconv.FormatInt(int64(v), 10)
	case int64:
		idStr = strconv.FormatInt(v, 10)
	}
	return MergeRequest{
		ID:           idStr,
		IID:          r.IID,
		Title:        r.Title,
		Description:  r.Description,
		State:        r.State,
		SourceBranch: src,
		TargetBranch: tgt,
		WebURL:       web,
	}
}

// ListOpenMergeRequests 查询指定源/目标分支的 opened MR（同时兼容原生 JSON 与 CodeArts result 包装、snake/camel 字段）。
func (c *CodeArtsClient) ListOpenMergeRequests(ctx context.Context, projectID, sourceBranch, targetBranch string) ([]MergeRequest, error) {
	pid := url.PathEscape(strings.TrimSpace(projectID))
	if pid == "" {
		return nil, fmt.Errorf("projectID 不能为空")
	}
	q := url.Values{}
	q.Set("state", "opened")
	if strings.TrimSpace(sourceBranch) != "" {
		q.Set("source_branch", strings.TrimSpace(sourceBranch))
	}
	if strings.TrimSpace(targetBranch) != "" {
		q.Set("target_branch", strings.TrimSpace(targetBranch))
	}
	endpoint := fmt.Sprintf("%s/projects/%s/merge_requests?%s", c.baseURL, pid, q.Encode())
	body, _, err := c.doJSON(ctx, http.MethodGet, endpoint, nil, []int{http.StatusOK})
	if err != nil {
		return nil, err
	}
	var rawList []rawMR
	if err := unmarshalMaybeWrapped(body, &rawList); err != nil {
		return nil, fmt.Errorf("解析 merge_requests 列表响应失败: %w", err)
	}
	res := make([]MergeRequest, 0, len(rawList))
	for _, r := range rawList {
		res = append(res, r.toDomain())
	}
	return res, nil
}

// CreateOrUpdateMergeRequest 幂等创建或复用更新已打开的 Merge Request（防刷屏）。
// 返回 (mr, created, err)。
func (c *CodeArtsClient) CreateOrUpdateMergeRequest(ctx context.Context, projectID string, req UpsertMRRequest) (*MergeRequest, bool, error) {
	src := strings.TrimSpace(req.SourceBranch)
	tgt := strings.TrimSpace(req.TargetBranch)
	if src == "" || tgt == "" {
		return nil, false, fmt.Errorf("source_branch 与 target_branch 不能为空")
	}
	if isProtectedDefaultBranch(src) {
		return nil, false, fmt.Errorf("安全护栏：禁止以保护分支 %q 作为 MR 源分支", src)
	}

	existing, err := c.ListOpenMergeRequests(ctx, projectID, src, tgt)
	if err != nil {
		return nil, false, err
	}
	pid := url.PathEscape(strings.TrimSpace(projectID))
	if len(existing) > 0 {
		mr := existing[0]
		endpoint := fmt.Sprintf("%s/projects/%s/merge_requests/%d", c.baseURL, pid, mr.IID)
		payload := map[string]any{
			"title":       req.Title,
			"description": req.Description,
		}
		body, _, err := c.doJSON(ctx, http.MethodPut, endpoint, payload, []int{http.StatusOK})
		if err != nil {
			return nil, false, err
		}
		var raw rawMR
		if err := unmarshalMaybeWrapped(body, &raw); err != nil {
			return nil, false, fmt.Errorf("解析更新 MR 响应失败: %w", err)
		}
		updated := raw.toDomain()
		return &updated, false, nil
	}

	endpoint := fmt.Sprintf("%s/projects/%s/merge_requests", c.baseURL, pid)
	payload := map[string]any{
		"source_branch":        src,
		"target_branch":        tgt,
		"title":                req.Title,
		"description":          req.Description,
		"remove_source_branch": req.RemoveSourceBranch,
	}
	body, _, err := c.doJSON(ctx, http.MethodPost, endpoint, payload, []int{http.StatusCreated, http.StatusOK})
	if err != nil {
		return nil, false, err
	}
	var raw rawMR
	if err := unmarshalMaybeWrapped(body, &raw); err != nil {
		return nil, false, fmt.Errorf("解析创建 MR 响应失败: %w", err)
	}
	created := raw.toDomain()
	return &created, true, nil
}

// PostMergeRequestNote 在指定 Merge Request 上发表评论。
func (c *CodeArtsClient) PostMergeRequestNote(ctx context.Context, projectID string, mrIID int64, bodyText string) (*MRNote, error) {
	pid := url.PathEscape(strings.TrimSpace(projectID))
	if pid == "" || mrIID <= 0 {
		return nil, fmt.Errorf("projectID 与合法 mrIID 不能为空")
	}
	endpoint := fmt.Sprintf("%s/projects/%s/merge_requests/%d/notes", c.baseURL, pid, mrIID)
	body, _, err := c.doJSON(ctx, http.MethodPost, endpoint, map[string]string{"body": bodyText}, []int{http.StatusCreated, http.StatusOK})
	if err != nil {
		return nil, err
	}
	var note MRNote
	if err := unmarshalMaybeWrapped(body, &note); err != nil {
		return nil, fmt.Errorf("解析 MR note 响应失败: %w", err)
	}
	return &note, nil
}

// ListMergeRequestChangedFiles 获取 MR 变更文件列表（调用 GET /projects/:id/merge_requests/:iid/changes）。
func (c *CodeArtsClient) ListMergeRequestChangedFiles(ctx context.Context, projectID string, mrIID int64) ([]string, error) {
	pid := url.PathEscape(strings.TrimSpace(projectID))
	if pid == "" || mrIID <= 0 {
		return nil, fmt.Errorf("projectID 与合法 mrIID 不能为空")
	}
	endpoint := fmt.Sprintf("%s/projects/%s/merge_requests/%d/changes", c.baseURL, pid, mrIID)
	body, _, err := c.doJSON(ctx, http.MethodGet, endpoint, nil, []int{http.StatusOK})
	if err != nil {
		return nil, err
	}
	var payload struct {
		Changes []struct {
			NewPath string `json:"new_path"`
			OldPath string `json:"old_path"`
		} `json:"changes"`
	}
	if err := unmarshalMaybeWrapped(body, &payload); err != nil {
		return nil, fmt.Errorf("解析 MR changes 响应失败: %w", err)
	}
	seen := make(map[string]bool)
	var files []string
	for _, ch := range payload.Changes {
		p := strings.TrimSpace(ch.NewPath)
		if p == "" {
			p = strings.TrimSpace(ch.OldPath)
		}
		if p != "" && !seen[p] {
			seen[p] = true
			files = append(files, p)
		}
	}
	return files, nil
}

func (c *CodeArtsClient) doJSON(ctx context.Context, method, endpoint string, payload any, okStatuses []int) ([]byte, int, error) {
	var bodyReader io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range c.extraHeaders {
		req.Header.Set(k, v)
	}
	if c.token != "" {
		req.Header.Set("PRIVATE-TOKEN", c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("请求 CodeArts API 失败: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("读取 CodeArts 响应失败: %w", err)
	}
	for _, ok := range okStatuses {
		if resp.StatusCode == ok {
			return respBody, resp.StatusCode, nil
		}
	}

	return nil, resp.StatusCode, parseAPIError(resp.StatusCode, respBody)
}

func parseAPIError(status int, body []byte) *APIError {
	var env struct {
		ErrorCode string `json:"error_code"`
		Code      string `json:"code"`
		ErrorMsg  string `json:"error_msg"`
		Message   any    `json:"message"`
		Error     string `json:"error"`
	}
	apiErr := &APIError{HTTPStatus: status}
	if json.Unmarshal(body, &env) == nil {
		if env.ErrorCode != "" {
			apiErr.Code = env.ErrorCode
		} else if env.Code != "" {
			apiErr.Code = env.Code
		}
		switch {
		case env.ErrorMsg != "":
			apiErr.Message = env.ErrorMsg
		case env.Error != "":
			apiErr.Message = env.Error
		case env.Message != nil:
			apiErr.Message = fmt.Sprintf("%v", env.Message)
		}
	}
	if apiErr.Message == "" {
		snippet := string(body)
		if len(snippet) > 256 {
			snippet = snippet[:256]
		}
		apiErr.Message = snippet
	}
	return apiErr
}

// unmarshalMaybeWrapped 同时兼容原生 GitLab JSON 与 CodeArts {"status":"success","result":...} 包装响应。
func unmarshalMaybeWrapped(body []byte, target any) error {
	var wrapped struct {
		Status string          `json:"status"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(body, &wrapped); err == nil && wrapped.Status == "success" && len(wrapped.Result) > 0 {
		return json.Unmarshal(wrapped.Result, target)
	}
	return json.Unmarshal(body, target)
}
