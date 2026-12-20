package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// EmbeddingProvider 抽象向量生成接口（默认由 OpenAI Compatible qwen-embedding 客户端实现）。
type EmbeddingProvider interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Dimensions() int
	ModelName() string
}

// OpenAIEmbeddingConfig 配置 OpenAI Compatible /v1/embeddings 客户端。
type OpenAIEmbeddingConfig struct {
	BaseURL    string
	APIKey     string
	Model      string        // 默认 "qwen-embedding"
	Dimensions int           // 默认 1024
	Timeout    time.Duration // 默认 30s
	BatchSize  int           // 默认 16
	HTTPClient *http.Client
}

// OpenAIEmbeddingClient 对接内网 qwen-embedding 等 OpenAI Compatible Embedding 服务。
type OpenAIEmbeddingClient struct {
	endpoint   string
	apiKey     string
	model      string
	dimensions int
	batchSize  int
	httpClient *http.Client
}

// NewOpenAIEmbeddingClient 构造 Embedding 客户端；严禁在错误消息中输出明文 APIKey。
func NewOpenAIEmbeddingClient(cfg OpenAIEmbeddingConfig) (*OpenAIEmbeddingClient, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("embedding base_url 不能为空")
	}
	endpoint := base
	switch {
	case strings.HasSuffix(endpoint, "/embeddings"):
		// 保持完整地址
	case strings.HasSuffix(endpoint, "/v1"):
		endpoint += "/embeddings"
	default:
		endpoint += "/v1/embeddings"
	}

	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = "qwen-embedding"
	}
	dims := cfg.Dimensions
	if dims <= 0 {
		dims = 1024
	}
	batch := cfg.BatchSize
	if batch <= 0 {
		batch = 16
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}

	return &OpenAIEmbeddingClient{
		endpoint:   endpoint,
		apiKey:     strings.TrimSpace(cfg.APIKey),
		model:      model,
		dimensions: dims,
		batchSize:  batch,
		httpClient: client,
	}, nil
}

func (c *OpenAIEmbeddingClient) Dimensions() int   { return c.dimensions }
func (c *OpenAIEmbeddingClient) ModelName() string { return c.model }

// Embed 按 BatchSize 分批调用 /v1/embeddings 并按原始索引顺序返回向量切片。
func (c *OpenAIEmbeddingClient) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	out := make([][]float32, len(texts))
	for start := 0; start < len(texts); start += c.batchSize {
		end := start + c.batchSize
		if end > len(texts) {
			end = len(texts)
		}
		batchVecs, err := c.embedBatch(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		for i, vec := range batchVecs {
			out[start+i] = vec
		}
	}
	return out, nil
}

type embeddingRequest struct {
	Model      string   `json:"model"`
	Input      []string `json:"input"`
	Dimensions int      `json:"dimensions,omitempty"`
}

type embeddingResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (c *OpenAIEmbeddingClient) embedBatch(ctx context.Context, batch []string) ([][]float32, error) {
	payload := embeddingRequest{
		Model:      c.model,
		Input:      batch,
		Dimensions: c.dimensions,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("调用 embedding 服务失败: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("读取 embedding 响应失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 仅返回状态码与截断错误摘要，绝不泄露认证头或 APIKey
		snippet := string(respBytes)
		if len(snippet) > 256 {
			snippet = snippet[:256]
		}
		return nil, fmt.Errorf("embedding 服务返回 HTTP %d: %s", resp.StatusCode, snippet)
	}

	var parsed embeddingResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, fmt.Errorf("解析 embedding JSON 失败: %w", err)
	}
	if len(parsed.Data) != len(batch) {
		return nil, fmt.Errorf("embedding 返回数量不匹配: 期望 %d，实际 %d", len(batch), len(parsed.Data))
	}

	vecs := make([][]float32, len(batch))
	for _, item := range parsed.Data {
		if item.Index < 0 || item.Index >= len(batch) {
			return nil, fmt.Errorf("embedding 返回非法 index=%d", item.Index)
		}
		vecs[item.Index] = item.Embedding
	}
	return vecs, nil
}

// AttachEmbeddings 使用 provider 为快照内所有切片生成并挂载向量；provider 为 nil 时直接跳过。
func AttachEmbeddings(ctx context.Context, snap *RepoIndexSnapshot, provider EmbeddingProvider) error {
	if snap == nil || provider == nil || len(snap.Chunks) == 0 {
		return nil
	}
	texts := make([]string, len(snap.Chunks))
	for i, ch := range snap.Chunks {
		if ch.HeadingPath != "" {
			texts[i] = ch.HeadingPath + "\n" + ch.Content
		} else {
			texts[i] = ch.Content
		}
	}
	vecs, err := provider.Embed(ctx, texts)
	if err != nil {
		return err
	}
	for i, v := range vecs {
		snap.Chunks[i].Embedding = v
		snap.Chunks[i].EmbeddingDim = len(v)
	}
	return nil
}
