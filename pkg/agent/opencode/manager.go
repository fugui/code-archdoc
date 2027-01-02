package opencode

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"code-archdoc/pkg/agent"
)

// ServerOptions 配置单托管常驻 opencode serve 守护管理器（ADR-15 D-2.1）。
type ServerOptions struct {
	BinaryPath          string
	Hostname            string        // 强制默认 127.0.0.1
	Port                int           // 0 自动分配空闲高端口
	HealthInterval      time.Duration // 默认 30s
	RestartGraceTimeout time.Duration // 默认 5s
	AllowedRefDirs      []string
	Providers           []ProviderBridgeConfig
}

// ManagedServer 托管单一常驻 opencode serve 子进程，提供自动拉起、配置热更新优雅重启与 AgentRunner 委托。
type ManagedServer struct {
	mu           sync.RWMutex
	opts         ServerOptions
	client       *ServeClient
	cmd          *exec.Cmd
	exitCh       chan struct{}
	tempRoot     string
	password     string
	port         int
	instanceGen  atomic.Int64
	activeOps    sync.WaitGroup
	stopCh       chan struct{}
	closed       bool
	restarting   bool
	lastStartErr string
}

// NewManagedServer 创建单托管常驻 opencode serve 管理器（需调用 Start 启动）。
func NewManagedServer(opts ServerOptions) *ManagedServer {
	if strings.TrimSpace(opts.Hostname) == "" {
		opts.Hostname = "127.0.0.1"
	}
	if opts.HealthInterval <= 0 {
		opts.HealthInterval = 30 * time.Second
	}
	if opts.RestartGraceTimeout <= 0 {
		opts.RestartGraceTimeout = 5 * time.Second
	}
	return &ManagedServer{
		opts:   opts,
		stopCh: make(chan struct{}),
	}
}

// ResolveBinary 查找可用 opencode 可执行文件。
func ResolveBinary(configured string) (string, error) {
	if c := strings.TrimSpace(configured); c != "" {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
		if lp, err := exec.LookPath(c); err == nil {
			return lp, nil
		}
		return "", fmt.Errorf("%w: 配置的二进制路径不可用 (%s)", agent.ErrRunnerUnavailable, c)
	}
	if lp, err := exec.LookPath("opencode"); err == nil {
		return lp, nil
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(home, ".opencode", "bin", "opencode"),
		filepath.Join(home, ".local", "bin", "opencode"),
		filepath.Join(home, ".npm-global", "bin", "opencode"),
		"/usr/local/bin/opencode",
	}
	for _, p := range candidates {
		if p != "" {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%w: 未检测到 opencode 二进制", agent.ErrRunnerUnavailable)
}

// Start 拉起单常驻 opencode serve 并启动后台健康监控协程。
func (m *ManagedServer) Start(ctx context.Context) error {
	if err := m.startProcessLocked(ctx); err != nil {
		return err
	}
	go m.healthWatchLoop()
	return nil
}

// ReloadConfig 写入最新 0600 配置，等待当前活跃任务完成后优雅重启 opencode serve（SIGTERM + 5s 强杀）。
func (m *ManagedServer) ReloadConfig(ctx context.Context, providers []ProviderBridgeConfig, allowedRefDirs []string) error {
	m.mu.Lock()
	m.opts.Providers = append([]ProviderBridgeConfig(nil), providers...)
	if allowedRefDirs != nil {
		m.opts.AllowedRefDirs = append([]string(nil), allowedRefDirs...)
	}
	m.restarting = true
	m.mu.Unlock()

	// 等待在途任务完成
	m.activeOps.Wait()

	m.mu.Lock()
	m.restarting = false
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil
	}

	m.stopCurrentProcess()
	return m.startProcessLocked(ctx)
}

// Close 优雅停止子进程并清理隔离临时目录。
func (m *ManagedServer) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	close(m.stopCh)
	m.mu.Unlock()

	m.stopCurrentProcess()
}

func (m *ManagedServer) Name() string { return "opencode" }

func (m *ManagedServer) HealthCheck(ctx context.Context) agent.HealthStatus {
	m.mu.RLock()
	cli := m.client
	lastErr := m.lastStartErr
	gen := m.instanceGen.Load()
	m.mu.RUnlock()

	if cli == nil {
		reason := lastErr
		if reason == "" {
			reason = agent.ErrRunnerUnavailable.Error()
		}
		return agent.HealthStatus{
			Available:   false,
			RunnerName:  m.Name(),
			InstanceGen: gen,
			Reason:      reason,
		}
	}
	return cli.HealthCheck(ctx)
}

func (m *ManagedServer) RunDocument(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
	cli, err := m.acquireClient()
	if err != nil {
		return nil, err
	}
	m.activeOps.Add(1)
	defer m.activeOps.Done()
	return cli.RunDocument(ctx, req, onEvent)
}

func (m *ManagedServer) ContinueSession(ctx context.Context, req agent.ContinueRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
	cli, err := m.acquireClient()
	if err != nil {
		return nil, err
	}
	m.activeOps.Add(1)
	defer m.activeOps.Done()
	return cli.ContinueSession(ctx, req, onEvent)
}

func (m *ManagedServer) SendChatTurn(ctx context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error) {
	cli, err := m.acquireClient()
	if err != nil {
		return nil, err
	}
	m.activeOps.Add(1)
	defer m.activeOps.Done()
	return cli.SendChatTurn(ctx, req, onEvent)
}

func (m *ManagedServer) Interrupt(ctx context.Context, sessionID string) error {
	cli, err := m.acquireClient()
	if err != nil {
		return err
	}
	return cli.Interrupt(ctx, sessionID)
}

func (m *ManagedServer) ProbeSession(ctx context.Context, sessionID, expectedWorkDir string) error {
	cli, err := m.acquireClient()
	if err != nil {
		return err
	}
	return cli.ProbeSession(ctx, sessionID, expectedWorkDir)
}

func (m *ManagedServer) DeleteSession(ctx context.Context, sessionID string) error {
	cli, err := m.acquireClient()
	if err != nil {
		return err
	}
	return cli.DeleteSession(ctx, sessionID)
}

// ListAvailableModels 代理查询常驻 opencode serve 当前合并宿主机配置后的可用模型目录。
func (m *ManagedServer) ListAvailableModels(ctx context.Context) (*agent.ModelCatalog, error) {
	cli, err := m.acquireClient()
	if err != nil {
		return &agent.ModelCatalog{
			Available: false,
			Models:    []agent.AvailableModel{},
			Reason:    err.Error(),
		}, nil
	}
	return cli.ListAvailableModels(ctx)
}

// ReloadRuntime 使用当前选项优雅重启托管 opencode serve，以重新加载宿主机 ~/.config/opencode/opencode.json。
func (m *ManagedServer) ReloadRuntime(ctx context.Context) error {
	m.mu.RLock()
	providers := append([]ProviderBridgeConfig(nil), m.opts.Providers...)
	allowedRefs := append([]string(nil), m.opts.AllowedRefDirs...)
	m.mu.RUnlock()
	return m.ReloadConfig(ctx, providers, allowedRefs)
}

func (m *ManagedServer) acquireClient() (*ServeClient, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || m.client == nil {
		if m.lastStartErr != "" {
			return nil, fmt.Errorf("%w: %s", agent.ErrRunnerUnavailable, m.lastStartErr)
		}
		return nil, agent.ErrRunnerUnavailable
	}
	return m.client, nil
}

func (m *ManagedServer) startProcessLocked(ctx context.Context) error {
	bin, err := ResolveBinary(m.opts.BinaryPath)
	if err != nil {
		m.mu.Lock()
		m.lastStartErr = err.Error()
		m.mu.Unlock()
		return err
	}

	port := m.opts.Port
	if port <= 0 {
		freePort, pErr := pickFreeLocalPort(m.opts.Hostname)
		if pErr != nil {
			return pErr
		}
		port = freePort
	}

	pass, err := GenerateRandomPassword()
	if err != nil {
		return err
	}

	tempRoot, err := os.MkdirTemp("", "archdoc-ocserve-*")
	if err != nil {
		return err
	}
	_ = os.Chmod(tempRoot, 0700)

	xdgData := filepath.Join(tempRoot, "xdg_data")
	ocDataDir := filepath.Join(xdgData, "opencode")
	xdgCache := filepath.Join(tempRoot, "xdg_cache")
	xdgState := filepath.Join(tempRoot, "xdg_state")
	for _, d := range []string{ocDataDir, xdgCache, xdgState} {
		if mkErr := os.MkdirAll(d, 0700); mkErr != nil {
			_ = os.RemoveAll(tempRoot)
			return mkErr
		}
	}
	inheritOpenCodeAuthFile(ocDataDir)

	m.mu.RLock()
	providers := append([]ProviderBridgeConfig(nil), m.opts.Providers...)
	allowedRefs := append([]string(nil), m.opts.AllowedRefDirs...)
	m.mu.RUnlock()

	cfgBytes, err := BuildServeConfigJSON(providers, allowedRefs)
	if err != nil {
		_ = os.RemoveAll(tempRoot)
		return err
	}
	cfgPath := filepath.Join(tempRoot, "archdoc-overlay.json")
	if err := os.WriteFile(cfgPath, cfgBytes, 0600); err != nil {
		_ = os.RemoveAll(tempRoot)
		return err
	}

	stderrBuf := newCappedBuffer(4096)
	cmd := exec.Command(bin, "serve", "--hostname", m.opts.Hostname, "--port", strconv.Itoa(port))
	cmd.Dir = tempRoot
	cmd.Stderr = stderrBuf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// 继承宿主机 HOME / XDG_CONFIG_HOME 以复用默认 opencode.json；仅隔离数据/缓存/状态目录防 SQLite 锁冲突
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"XDG_DATA_HOME=" + xdgData,
		"XDG_CACHE_HOME=" + xdgCache,
		"XDG_STATE_HOME=" + xdgState,
		"OPENCODE_CONFIG=" + cfgPath,
		"OPENCODE_SERVER_PASSWORD=" + pass,
		"OPENCODE_DISABLE_AUTOUPDATE=true",
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
		"CI=true",
		"NO_COLOR=1",
		"TERM=dumb",
	}
	if hostHome := strings.TrimSpace(os.Getenv("HOME")); hostHome != "" {
		env = append(env, "HOME="+hostHome)
	} else if uHome, hErr := os.UserHomeDir(); hErr == nil && strings.TrimSpace(uHome) != "" {
		env = append(env, "HOME="+uHome)
	}
	if hostXDGConfig := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); hostXDGConfig != "" {
		env = append(env, "XDG_CONFIG_HOME="+hostXDGConfig)
	}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			env = append(env, k+"="+v)
		}
	}
	cmd.Env = env

	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(tempRoot)
		m.mu.Lock()
		m.lastStartErr = err.Error()
		m.mu.Unlock()
		return fmt.Errorf("启动 opencode serve 失败: %w", err)
	}

	exit := &managedExit{ch: make(chan struct{})}
	go func() {
		exit.err = cmd.Wait()
		close(exit.ch)
	}()

	gen := m.instanceGen.Add(1)
	baseURL := fmt.Sprintf("http://%s:%d", m.opts.Hostname, port)
	cli := NewServeClient(ClientConfig{
		BaseURL:     baseURL,
		Password:    pass,
		InstanceGen: gen,
	})

	// 等待就绪（最多 15 秒，兼容异步位置初始化加载宿主机 providers 与只读 Agent），同时监听子进程早退
	readyTimer := time.NewTimer(15 * time.Second)
	defer readyTimer.Stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()

	var lastReason string
	var exitedEarly bool
	ready := false

	checkOnce := func() bool {
		st := cli.HealthCheck(ctx)
		if st.Available {
			return true
		}
		if strings.TrimSpace(st.Reason) != "" {
			lastReason = strings.TrimSpace(st.Reason)
		}
		return false
	}

	if checkOnce() {
		ready = true
	}
waitLoop:
	for !ready {
		select {
		case <-exit.ch:
			exitedEarly = true
			break waitLoop
		case <-ctx.Done():
			if lastReason == "" {
				lastReason = fmt.Sprintf("上下文已取消: %v", ctx.Err())
			}
			break waitLoop
		case <-readyTimer.C:
			break waitLoop
		case <-ticker.C:
			if checkOnce() {
				ready = true
			}
		}
	}
	if !ready {
		cli.Close()
		if !exitedEarly {
			killProcessGroup(cmd, exit.ch, m.opts.RestartGraceTimeout)
		}
		_ = os.RemoveAll(tempRoot)
		stderrSnippet := strings.TrimSpace(stderrBuf.String())
		var err error
		if exitedEarly {
			parts := []string{"opencode serve 启动后提前退出"}
			if exit.err != nil {
				parts = append(parts, fmt.Sprintf("exit=%v", exit.err))
			}
			if lastReason != "" {
				parts = append(parts, fmt.Sprintf("最后探活失败: %s", lastReason))
			}
			if stderrSnippet != "" {
				parts = append(parts, fmt.Sprintf("stderr: %s", stderrSnippet))
			}
			err = fmt.Errorf("%w: %s", agent.ErrRunnerUnavailable, strings.Join(parts, "; "))
		} else {
			parts := []string{"opencode serve 启动就绪探测超时"}
			if lastReason != "" {
				parts = append(parts, fmt.Sprintf("最后探活失败: %s", lastReason))
			}
			if stderrSnippet != "" {
				parts = append(parts, fmt.Sprintf("stderr: %s", stderrSnippet))
			}
			err = fmt.Errorf("%w: %s", agent.ErrRunnerUnavailable, strings.Join(parts, "; "))
		}
		m.mu.Lock()
		m.lastStartErr = err.Error()
		m.mu.Unlock()
		return err
	}

	m.mu.Lock()
	m.cmd = cmd
	m.exitCh = exit.ch
	m.client = cli
	m.tempRoot = tempRoot
	m.password = pass
	m.port = port
	m.lastStartErr = ""
	m.mu.Unlock()

	// 监控子进程意外退出（复用唯一 exit.ch，避免重复调用 cmd.Wait）
	go func(watchedCh <-chan struct{}, watchedGen int64) {
		<-watchedCh
		m.mu.RLock()
		isClosed := m.closed
		isRestarting := m.restarting
		curGen := m.instanceGen.Load()
		m.mu.RUnlock()
		if !isClosed && !isRestarting && curGen == watchedGen {
			_ = m.startProcessLocked(context.Background())
		}
	}(exit.ch, gen)

	return nil
}

func (m *ManagedServer) stopCurrentProcess() {
	m.mu.Lock()
	cmd := m.cmd
	exitCh := m.exitCh
	cli := m.client
	tempRoot := m.tempRoot
	grace := m.opts.RestartGraceTimeout
	m.cmd = nil
	m.exitCh = nil
	m.client = nil
	m.tempRoot = ""
	m.mu.Unlock()

	if cli != nil {
		cli.Close()
	}
	if cmd != nil {
		killProcessGroup(cmd, exitCh, grace)
	}
	if tempRoot != "" {
		_ = os.RemoveAll(tempRoot)
	}
}

func (m *ManagedServer) healthWatchLoop() {
	ticker := time.NewTicker(m.opts.HealthInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.mu.RLock()
			closed := m.closed
			restarting := m.restarting
			m.mu.RUnlock()
			if closed || restarting {
				continue
			}
			st := m.HealthCheck(context.Background())
			if !st.Available {
				m.stopCurrentProcess()
				_ = m.startProcessLocked(context.Background())
			}
		}
	}
}

type managedExit struct {
	ch  chan struct{}
	err error
}

type cappedBuffer struct {
	mu  sync.Mutex
	max int
	buf bytes.Buffer
}

func newCappedBuffer(max int) *cappedBuffer {
	return &cappedBuffer{max: max}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remain := b.max - b.buf.Len()
	if remain > 0 {
		if len(p) > remain {
			_, _ = b.buf.Write(p[:remain])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func killProcessGroup(cmd *exec.Cmd, exitCh <-chan struct{}, grace time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)

	if exitCh == nil {
		return
	}
	select {
	case <-exitCh:
		return
	case <-time.After(grace):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		select {
		case <-exitCh:
		case <-time.After(2 * time.Second):
		}
	}
}

func pickFreeLocalPort(host string) (int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = ln.Close() }()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("无法解析本地监听端口")
	}
	return addr.Port, nil
}

// inheritOpenCodeAuthFile 将宿主机 auth.json 认证凭据继承到隔离数据目录（优先软链，失败则 0600 复制）。
func inheritOpenCodeAuthFile(destOpenCodeDir string) {
	srcAuthPath := ""
	if xdgData := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdgData != "" {
		cand := filepath.Join(xdgData, "opencode", "auth.json")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			srcAuthPath = cand
		}
	}
	if srcAuthPath == "" {
		if home, hErr := os.UserHomeDir(); hErr == nil && strings.TrimSpace(home) != "" {
			cand := filepath.Join(home, ".local", "share", "opencode", "auth.json")
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				srcAuthPath = cand
			}
		}
	}
	if srcAuthPath == "" {
		return
	}
	destAuthPath := filepath.Join(destOpenCodeDir, "auth.json")
	if symErr := os.Symlink(srcAuthPath, destAuthPath); symErr != nil {
		if content, rErr := os.ReadFile(srcAuthPath); rErr == nil {
			_ = os.WriteFile(destAuthPath, content, 0600)
		}
	}
}
