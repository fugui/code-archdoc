package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/llm"
)

// ErrInvalidOpenCodeModel 表示传入的 OpenCode 模型标识格式非法（HTTP 400 INVALID_PARAM）。
var ErrInvalidOpenCodeModel = errors.New("OpenCode 模型标识非法")

type openCodeSettingsFile struct {
	DefaultModel string `json:"default_model"`
}

// OpenCodeModelCatalogVO 返回给前端的实时可用模型清单与三级默认解析信息（不含任何凭据）。
type OpenCodeModelCatalogVO struct {
	Available         bool                   `json:"available"`
	ConfiguredDefault string                 `json:"configured_default"` // 平台级「LLM 模型配置」选定的默认模型，空表示跟随宿主机
	SystemDefault     string                 `json:"system_default"`     // 宿主机 opencode.json 中的默认模型
	EffectiveDefault  string                 `json:"effective_default"`  // 当前实际生效的默认模型
	Models            []agent.AvailableModel `json:"models"`
	Reason            string                 `json:"reason,omitempty"`
}

// OpenCodeModelService 管理平台级 OpenCode 默认模型选择、实时目录探测与统一模型解析优先级：
// 任务当次指定 -> DocType preferred_model -> 平台全局默认 -> 宿主机 opencode.json 默认。
type OpenCodeModelService struct {
	runner        agent.AgentRunner
	settingsPath  string
	govRepo       GovernanceRepo
	mu            sync.RWMutex
	cachedDefault string
}

// NewOpenCodeModelService 构造服务并尝试加载已持久化的平台默认模型配置。
func NewOpenCodeModelService(runner agent.AgentRunner, settingsPath string, govRepo GovernanceRepo) *OpenCodeModelService {
	svc := &OpenCodeModelService{
		runner:       runner,
		settingsPath: strings.TrimSpace(settingsPath),
		govRepo:      govRepo,
	}
	svc.loadFromDisk()
	return svc
}

func (s *OpenCodeModelService) loadFromDisk() {
	if s.settingsPath == "" {
		return
	}
	data, err := os.ReadFile(s.settingsPath)
	if err != nil {
		return
	}
	var parsed openCodeSettingsFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		return
	}
	val := strings.TrimSpace(parsed.DefaultModel)
	if val == "" || ValidateOpenCodeModelID(val) == nil {
		s.cachedDefault = val
	}
}

// ValidateOpenCodeModelID 校验 OpenCode 模型标识是否为合法的 provider/model 格式（兼容 vllm//model）。
func ValidateOpenCodeModelID(raw string) error {
	val := strings.TrimSpace(raw)
	if val == "" {
		return fmt.Errorf("%w: 模型标识不能为空", ErrInvalidOpenCodeModel)
	}
	if utf8.RuneCountInString(val) > 128 {
		return fmt.Errorf("%w: 模型标识不能超过 128 个字符", ErrInvalidOpenCodeModel)
	}
	for _, r := range val {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("%w: 模型标识不能包含空白或控制字符", ErrInvalidOpenCodeModel)
		}
	}
	parts := strings.SplitN(val, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return fmt.Errorf("%w: 必须为 provider/model 格式（例如 zhipuai-coding-plan/glm-5.3-flash）", ErrInvalidOpenCodeModel)
	}
	return nil
}

// GetDefaultModel 返回当前配置的平台级全局默认模型（空表示跟随宿主机 opencode.json 默认）。
func (s *OpenCodeModelService) GetDefaultModel() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cachedDefault
}

// SetDefaultModel 校验并原子持久化平台级全局默认模型（传空字符串恢复跟随宿主机 opencode.json 默认）。
func (s *OpenCodeModelService) SetDefaultModel(modelID string) (prev string, next string, err error) {
	cleaned := strings.TrimSpace(modelID)
	if cleaned != "" {
		if err := ValidateOpenCodeModelID(cleaned); err != nil {
			return "", "", err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	prev = s.cachedDefault
	if s.settingsPath != "" {
		dir := filepath.Dir(s.settingsPath)
		if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
			return prev, prev, fmt.Errorf("创建模型配置目录失败: %w", mkErr)
		}
		payload, mErr := json.MarshalIndent(openCodeSettingsFile{DefaultModel: cleaned}, "", "  ")
		if mErr != nil {
			return prev, prev, mErr
		}
		tmpFile, tErr := os.CreateTemp(dir, ".opencode_model_settings.*.tmp")
		if tErr != nil {
			return prev, prev, fmt.Errorf("创建临时模型配置文件失败: %w", tErr)
		}
		tmpName := tmpFile.Name()
		if _, wErr := tmpFile.Write(payload); wErr != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpName)
			return prev, prev, fmt.Errorf("写入模型配置失败: %w", wErr)
		}
		if cErr := tmpFile.Close(); cErr != nil {
			_ = os.Remove(tmpName)
			return prev, prev, cErr
		}
		_ = os.Chmod(tmpName, 0o600)
		if rErr := os.Rename(tmpName, s.settingsPath); rErr != nil {
			_ = os.Remove(tmpName)
			return prev, prev, fmt.Errorf("原子落盘模型配置失败: %w", rErr)
		}
	}
	s.cachedDefault = cleaned
	return prev, cleaned, nil
}

// GetModelCatalog 实时探测托管 OpenCode 的可用模型清单与系统默认模型，并计算当前生效默认模型。
func (s *OpenCodeModelService) GetModelCatalog(ctx context.Context) (*OpenCodeModelCatalogVO, error) {
	configured := s.GetDefaultModel()
	vo := &OpenCodeModelCatalogVO{
		Available:         false,
		ConfiguredDefault: configured,
		EffectiveDefault:  configured,
		Models:            []agent.AvailableModel{},
	}
	if s.runner == nil {
		vo.Reason = "OpenCode 运行时未初始化"
		return vo, nil
	}
	provider, ok := s.runner.(agent.ModelCatalogProvider)
	if !ok {
		hc := s.runner.HealthCheck(ctx)
		vo.Available = hc.Available
		vo.Reason = hc.Reason
		return vo, nil
	}
	cat, err := provider.ListAvailableModels(ctx)
	if err != nil {
		vo.Reason = err.Error()
		return vo, nil
	}
	if cat == nil {
		vo.Reason = "OpenCode 未返回模型目录"
		return vo, nil
	}
	vo.Available = cat.Available
	vo.SystemDefault = strings.TrimSpace(cat.DefaultModel)
	vo.Reason = cat.Reason
	if len(cat.Models) > 0 {
		vo.Models = cat.Models
	}
	if vo.EffectiveDefault == "" {
		vo.EffectiveDefault = vo.SystemDefault
	}
	return vo, nil
}

// ReloadRuntime 重载托管 opencode serve 以重新加载宿主机 ~/.config/opencode/opencode.json，并返回最新模型目录。
func (s *OpenCodeModelService) ReloadRuntime(ctx context.Context) (*OpenCodeModelCatalogVO, error) {
	if s.runner == nil {
		return nil, agent.ErrRunnerUnavailable
	}
	reloader, ok := s.runner.(agent.ConfigReloader)
	if !ok {
		return s.GetModelCatalog(ctx)
	}
	if err := reloader.ReloadRuntime(ctx); err != nil {
		return nil, err
	}
	return s.GetModelCatalog(ctx)
}

// ResolveAgentModelRef 按统一优先级解析 OpenCode 模型引用：
//  1. taskOverride（任务/会话当次指定）
//  2. docTypePreferred（文档类型 preferred_model）
//  3. configuredDefault（平台全局默认）
//  4. 空 ModelRef（完全交由宿主机 opencode.json 默认 model，零 archdoc_llm_configs 强依赖）
func (s *OpenCodeModelService) ResolveAgentModelRef(ctx context.Context, taskOverride, docTypePreferred string) (agent.ModelRef, error) {
	if ov := strings.TrimSpace(taskOverride); ov != "" {
		if strings.Contains(ov, "/") {
			if err := ValidateOpenCodeModelID(ov); err != nil {
				return agent.ModelRef{}, err
			}
			return agent.ModelRef{
				OpenCodeModel: ov,
				Label:         truncateRunes("[opencode] "+ov, 128),
			}, nil
		}
		if s.govRepo != nil {
			if ep, cfg, err := ResolveLLMEndpoint(ctx, s.govRepo, ov); err == nil {
				return legacyEndpointToModelRef(ep, cfg), nil
			}
		}
		return agent.ModelRef{}, fmt.Errorf("%w: %q", ErrInvalidOpenCodeModel, ov)
	}

	if pref := strings.TrimSpace(docTypePreferred); pref != "" {
		if strings.Contains(pref, "/") {
			if err := ValidateOpenCodeModelID(pref); err != nil {
				return agent.ModelRef{}, err
			}
			return agent.ModelRef{
				OpenCodeModel: pref,
				Label:         truncateRunes("[opencode] "+pref, 128),
			}, nil
		}
		if s.govRepo != nil {
			ep, cfg, err := ResolveLLMEndpoint(ctx, s.govRepo, pref)
			if err != nil {
				return agent.ModelRef{}, err
			}
			return legacyEndpointToModelRef(ep, cfg), nil
		}
	}

	if def := s.GetDefaultModel(); def != "" {
		return agent.ModelRef{
			OpenCodeModel: def,
			Label:         truncateRunes("[opencode] "+def, 128),
		}, nil
	}

	return agent.ModelRef{
		Label: "[opencode] default",
	}, nil
}

func legacyEndpointToModelRef(ep llm.EndpointConfig, cfg *models.LLMConfig) agent.ModelRef {
	if cfg != nil && strings.TrimSpace(cfg.OpenCodeModel) != "" {
		oc := strings.TrimSpace(cfg.OpenCodeModel)
		return agent.ModelRef{
			OpenCodeModel: oc,
			Label:         truncateRunes("[opencode] "+oc, 128),
		}
	}
	label := strings.TrimSpace(ep.ModelName)
	if cfg != nil && strings.TrimSpace(cfg.ModelName) != "" {
		label = strings.TrimSpace(cfg.ModelName)
	}
	return agent.ModelRef{
		ProviderID: "archdoc_ep",
		ModelID:    strings.TrimSpace(ep.ModelName),
		BaseURL:    strings.TrimSpace(ep.BaseURL),
		APIKey:     ep.APIKey,
		Label:      truncateRunes("[opencode] "+label, 128),
	}
}
