package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClient_ChatCompletionAndUserAgent(t *testing.T) {
	var gotUA string
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "qwen3-test",
			"choices": []map[string]any{{
				"message":       map[string]any{"role": "assistant", "content": "精修完成"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens":     120,
				"completion_tokens": 45,
				"total_tokens":      165,
			},
		})
	}))
	defer srv.Close()

	cli := NewClient().WithUserAgent("Code-Archdoc/test")
	resp, err := cli.ChatCompletion(context.Background(), EndpointConfig{
		BaseURL:        srv.URL + "/v1",
		ModelName:      "qwen3-test",
		APIKey:         "secret-token",
		TimeoutSeconds: 10,
	}, ChatRequest{
		Messages: []Message{{Role: "user", Content: "请润色"}},
	})
	if err != nil {
		t.Fatalf("ChatCompletion failed: %v", err)
	}
	if resp.Content != "精修完成" || resp.Usage.PromptTokens != 120 || resp.Usage.CompletionTokens != 45 {
		t.Fatalf("unexpected resp: %+v", resp)
	}
	if gotUA != "Code-Archdoc/test" || gotAuth != "Bearer secret-token" {
		t.Fatalf("unexpected headers ua=%q auth=%q", gotUA, gotAuth)
	}
}

func TestClient_RetriesTransientServerError(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"busy"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{"role": "assistant", "content": "ok-after-retry"},
			}},
		})
	}))
	defer srv.Close()

	cli := NewClient()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := cli.ChatCompletion(ctx, EndpointConfig{
		BaseURL:        srv.URL,
		ModelName:      "m1",
		MaxRetries:     2,
		TimeoutSeconds: 5,
	}, ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("expected retry success, got %v", err)
	}
	if resp.Content != "ok-after-retry" || attempts.Load() != 2 {
		t.Fatalf("unexpected retry outcome: content=%q attempts=%d", resp.Content, attempts.Load())
	}
}

func TestClient_StreamChatCompletion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"世界\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	cli := NewClient()
	var deltas strings.Builder
	resp, err := cli.ChatCompletionStream(context.Background(), EndpointConfig{
		BaseURL:        srv.URL,
		ModelName:      "m1",
		TimeoutSeconds: 5,
	}, ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Stream:   true,
	}, func(delta string) error {
		deltas.WriteString(delta)
		return nil
	})
	if err != nil {
		t.Fatalf("ChatCompletionStream failed: %v", err)
	}
	if deltas.String() != "你好世界" || resp.Content != "你好世界" {
		t.Fatalf("unexpected stream result: deltas=%q content=%q", deltas.String(), resp.Content)
	}
}
