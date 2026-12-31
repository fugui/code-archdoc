package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

type rawSSEEvent struct {
	EventType string
	SessionID string
	Payload   map[string]any
}

// sseHub 订阅单常驻 opencode serve 的实例级 /api/event SSE 流，并严格按 sessionID 分流投递。
type sseHub struct {
	baseURL    string
	authHeader string
	httpClient *http.Client

	mu     sync.RWMutex
	subs   map[string]map[chan rawSSEEvent]struct{}
	closed bool

	cancel context.CancelFunc
	ready  chan struct{}
	once   sync.Once
}

func newSSEHub(baseURL, authHeader string, httpClient *http.Client) *sseHub {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	return &sseHub{
		baseURL:    strings.TrimRight(baseURL, "/"),
		authHeader: authHeader,
		httpClient: httpClient,
		subs:       make(map[string]map[chan rawSSEEvent]struct{}),
		ready:      make(chan struct{}),
	}
}

func (h *sseHub) Start() {
	h.once.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		h.mu.Lock()
		h.cancel = cancel
		h.mu.Unlock()
		go h.loop(ctx)
	})
}

func (h *sseHub) WaitReady(ctx context.Context) error {
	h.Start()
	select {
	case <-h.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(3 * time.Second):
		// 即使首次握手较慢也允许主路径继续并通过 /message 对账兜底
		return nil
	}
}

func (h *sseHub) Close() {
	h.mu.Lock()
	h.closed = true
	cancel := h.cancel
	for sid, set := range h.subs {
		for ch := range set {
			close(ch)
		}
		delete(h.subs, sid)
	}
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (h *sseHub) Subscribe(sessionID string) (<-chan rawSSEEvent, func()) {
	ch := make(chan rawSSEEvent, 128)
	h.mu.Lock()
	if !h.closed {
		if h.subs[sessionID] == nil {
			h.subs[sessionID] = make(map[chan rawSSEEvent]struct{})
		}
		h.subs[sessionID][ch] = struct{}{}
	} else {
		close(ch)
	}
	h.mu.Unlock()

	unsub := func() {
		h.mu.Lock()
		if set, ok := h.subs[sessionID]; ok {
			if _, exists := set[ch]; exists {
				delete(set, ch)
				close(ch)
			}
			if len(set) == 0 {
				delete(h.subs, sessionID)
			}
		}
		h.mu.Unlock()
	}
	return ch, unsub
}

func (h *sseHub) loop(ctx context.Context) {
	markReady := sync.Once{}
	signalReady := func() {
		markReady.Do(func() { close(h.ready) })
	}

	backoff := 100 * time.Millisecond
	for {
		if ctx.Err() != nil {
			signalReady()
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+"/api/event", nil)
		if err != nil {
			signalReady()
			return
		}
		req.Header.Set("Accept", "text/event-stream")
		if h.authHeader != "" {
			req.Header.Set("Authorization", h.authHeader)
		}
		resp, err := h.httpClient.Do(req)
		if err != nil {
			select {
			case <-ctx.Done():
				signalReady()
				return
			case <-time.After(backoff):
				if backoff < 2*time.Second {
					backoff *= 2
				}
				continue
			}
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			select {
			case <-ctx.Done():
				signalReady()
				return
			case <-time.After(backoff):
				if backoff < 2*time.Second {
					backoff *= 2
				}
				continue
			}
		}

		backoff = 100 * time.Millisecond
		signalReady()
		h.consumeStream(resp)
		_ = resp.Body.Close()
	}
}

func (h *sseHub) consumeStream(resp *http.Response) {
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	var eventName string
	var dataLines []string

	flush := func() {
		if len(dataLines) == 0 {
			eventName = ""
			return
		}
		rawData := strings.Join(dataLines, "\n")
		evType := strings.TrimSpace(eventName)
		eventName = ""
		dataLines = nil

		var payload map[string]any
		if err := json.Unmarshal([]byte(rawData), &payload); err != nil {
			return
		}
		if evType == "" {
			if t, ok := payload["type"].(string); ok {
				evType = strings.TrimSpace(t)
			}
		}
		sid := extractSessionID(payload)
		if sid == "" {
			return
		}
		h.dispatch(rawSSEEvent{
			EventType: evType,
			SessionID: sid,
			Payload:   payload,
		})
	}

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
}

func (h *sseHub) dispatch(ev rawSSEEvent) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.closed {
		return
	}
	set, ok := h.subs[ev.SessionID]
	if !ok {
		return
	}
	for ch := range set {
		select {
		case ch <- ev:
		default:
			// 缓冲满时跳过最旧帧防阻塞全局 SSE 消费循环
		}
	}
}

func extractSessionID(payload map[string]any) string {
	if data, ok := payload["data"].(map[string]any); ok {
		for _, k := range []string{"sessionID", "session_id"} {
			if v, ok := data[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	for _, k := range []string{"sessionID", "session_id"} {
		if v, ok := payload[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if props, ok := payload["properties"].(map[string]any); ok {
		for _, k := range []string{"sessionID", "session_id"} {
			if v, ok := props[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		if info, ok := props["info"].(map[string]any); ok {
			if v, ok := info["sessionID"].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}
