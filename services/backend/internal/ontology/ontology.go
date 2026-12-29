// Package ontology 实现本体对接（§6.10）：MCP facade 客户端、双反向代理、
// 运行方案 guide 注入、healthz 探测。主平台不实现本体，只做四个对接点。
package ontology

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/ontoagents/ontoagents/backend/internal/tool"
)

// Service 本体对接服务（P1 主线路径：Runtime Manager facade + 构建平面）。
// D-O15/REQ-110：semantica worker 反代（SemanticaURL :8093）已随「去-semantica 化」移除，
// 消费/审计走主平台自研 KG 与审计端点（api 层 /api/kg、/api/audit）。
type Service struct {
	MCPURL      string        // facade MCP 端点（ONTOLOGY_MCP_URL，默认 http://127.0.0.1:8090/mcp）
	RuntimeURL  string        // 运行平面（RUNTIME_MGR_URL，默认 http://127.0.0.1:8090）
	BuildURL    string        // 构建平面（BUILD_SVC_URL，默认 http://127.0.0.1:8091）
	DialTimeout time.Duration // ONTOLOGY_DIAL_TIMEOUT，默认 3s（仅约束建连拨号）
	// HeaderTimeout 反代等待上游响应头的上限（ONTOLOGY_RESPONSE_HEADER_TIMEOUT，默认 0 = 不限）。
	// 默认不限的原因：OntoChat turn（REQ-103 模式 A）为同步 LLM 生成端点，生成完成才写响应头，
	// 可达分钟级——此前误用 DialTimeout 填 ResponseHeaderTimeout（3s），LLM 轮必超时，
	// 被误报为「本体服务不可达」（2026-09-27 开发者报障修复）。
	HeaderTimeout time.Duration
}

// NewService 从环境变量构建；始终返回可用实例（不可达由调用方降级）。
func NewService() *Service {
	s := &Service{
		RuntimeURL:  getenv("RUNTIME_MGR_URL", "http://127.0.0.1:8090"),
		BuildURL:    getenv("BUILD_SVC_URL", "http://127.0.0.1:8091"),
		DialTimeout: 3 * time.Second,
	}
	// REQ-518/M325：ONTOLOGY_MCP_URL 缺省自 RUNTIME_MGR_URL 派生（同一服务的 /mcp 路径）——
	// 容器编排只配 RUNTIME_MGR_URL 时 MCP 面自动可达；原独立默认 127.0.0.1:8090/mcp 在容器内
	// 打进 backend 自身容器，onto_* 工具静默缺失（ontology.unavailable 外显但部署文档无修复路径）。
	if v := os.Getenv("ONTOLOGY_MCP_URL"); v != "" {
		s.MCPURL = v
	} else {
		s.MCPURL = strings.TrimRight(s.RuntimeURL, "/") + "/mcp"
	}
	if v := os.Getenv("ONTOLOGY_DIAL_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			s.DialTimeout = d
		}
	}
	if v := os.Getenv("ONTOLOGY_RESPONSE_HEADER_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			s.HeaderTimeout = d
		}
	}
	return s
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// FetchTools 从 facade 拉 onto_* 工具并转为 Eino 工具（§6.10-1，复用 M9 MCP 装载）。
// 工具名统一加 ontology__ 前缀（与 Agent 级 MCP server 命名规则一致）。
func (s *Service) FetchTools(ctx context.Context) ([]einotool.BaseTool, error) {
	return tool.FetchMCPTools(ctx, "ontology", s.MCPURL, s.DialTimeout)
}

// Guide 运行方案指引（装配时注入 Agent 指引，§6.10-3）。
// Manager 端点：GET /api/runtime-profiles/{id}/guide?ontology_id=…
func (s *Service) FetchGuide(ctx context.Context, profileID, ontologyID string) (string, error) {
	u := fmt.Sprintf("%s/api/runtime-profiles/%s/guide", s.RuntimeURL, url.PathEscape(profileID))
	if ontologyID != "" {
		u += "?ontology_id=" + url.QueryEscape(ontologyID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: s.DialTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("guide 接口返回 %d", resp.StatusCode)
	}
	var out struct {
		Guide string `json:"guide"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		// 非 JSON 时按纯文本处理（Manager 可能直接回 text）
		return "", fmt.Errorf("guide 响应解析失败: %w", err)
	}
	return out.Guide, nil
}

// Reachable healthz 探测：运行平面 /healthz 可达性（1s 预算，healthz 汇总可见 §6.10-4）。
func (s *Service) Reachable(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.RuntimeURL+"/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := (&http.Client{Timeout: time.Second}).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode < 500
}

// OntoVocab 本体约束抽取的只读词表投影（M36/KB-6③，I3 裁定：本体侧只暴露只读词表 API，
// 不反向依赖知识库——「运行期单向 本体→KB」的兑现点）。
type OntoVocab struct {
	Name      string   `json:"name"`
	Concepts  []string `json:"concepts"`  // 概念标签优先、名兜底（≤120，超出截断）
	Relations []string `json:"relations"` // 关系标签优先、名兜底（≤60）
}

// FetchSpecVocab 拉构建平面本体 spec 并投影为抽取词表（GET /api/ontologies/{id}/spec）。
func (s *Service) FetchSpecVocab(ctx context.Context, ontologyID string) (*OntoVocab, error) {
	u := fmt.Sprintf("%s/api/ontologies/%s/spec", s.BuildURL, url.PathEscape(ontologyID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("构建平面不可达（%s）: %w", s.BuildURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("spec 接口返回 %d", resp.StatusCode)
	}
	var spec struct {
		Name     string `json:"name"`
		Concepts []struct {
			Name  string `json:"name"`
			Label string `json:"label"`
		} `json:"concepts"`
		Relations []struct {
			Name  string `json:"name"`
			Label string `json:"label"`
		} `json:"relations"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&spec); err != nil {
		return nil, fmt.Errorf("spec 响应解析失败: %w", err)
	}
	out := &OntoVocab{Name: spec.Name, Concepts: []string{}, Relations: []string{}}
	seenC := map[string]bool{}
	for _, c := range spec.Concepts {
		for _, v := range []string{c.Label, c.Name} {
			if v = strings.TrimSpace(v); v != "" && !seenC[v] {
				seenC[v] = true
				out.Concepts = append(out.Concepts, v)
			}
		}
	}
	seenR := map[string]bool{}
	for _, r := range spec.Relations {
		for _, v := range []string{r.Label, r.Name} {
			if v = strings.TrimSpace(v); v != "" && !seenR[v] {
				seenR[v] = true
				out.Relations = append(out.Relations, v)
			}
		}
	}
	return out, nil
}

// BuildProxy 构建平面反代：/api/ontologies* → BUILD_SVC_URL（§6.10-2，同源透传免跨域）。
func (s *Service) BuildProxy() http.Handler { return s.newProxy(s.BuildURL) }

// RuntimeProxy 运行平面反代：/api/runtime-profiles* → RUNTIME_MGR_URL。
func (s *Service) RuntimeProxy() http.Handler { return s.newProxy(s.RuntimeURL) }

func (s *Service) newProxy(target string) http.Handler {
	tu, err := url.Parse(target)
	if err != nil {
		// 配置错误时退化为 502 handler
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeErrJSON(w, http.StatusBadGateway, "本体服务地址配置无效: "+target)
		})
	}
	rp := httputil.NewSingleHostReverseProxy(tu)
	orig := rp.ErrorHandler
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, perr error) {
		if orig != nil {
			orig(w, r, perr)
			return
		}
		// 附带底层错误：dial 失败=真不可达；其余（如上游处理超时）按细节排查，不都叫「不可达」
		writeErrJSON(w, http.StatusBadGateway, fmt.Sprintf("本体服务不可达: %s（%v）", target, perr))
	}
	// 拨号超时对齐 ONTOLOGY_DIAL_TIMEOUT（§9）；响应头超时独立（HeaderTimeout，默认不限——
	// OntoChat turn 为同步 LLM 生成，响应头在生成完成后才返回，可达分钟级）
	rp.Transport = &http.Transport{
		DialContext:           (&net.Dialer{Timeout: s.DialTimeout}).DialContext,
		ResponseHeaderTimeout: s.HeaderTimeout,
	}
	return rp
}

func writeErrJSON(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// Issue 本体挂载降级原因（§6.10-4：dial 失败/方案停止 → ontology.unavailable 事件）。
type Issue struct {
	ProfileID string `json:"profile_id"`
	Reason    string `json:"reason"`
}

// MountOf 判断会话是否挂载本体（runtime_profile_id + ontology_enabled，O-6）。
func MountOf(profileID *string, enabled bool) (string, bool) {
	if !enabled || profileID == nil || *profileID == "" {
		return "", false
	}
	return *profileID, true
}

// MountsOf 会话本体挂载集合（REQ-619/M427 多选）：enabled=false → 空；
// ids 非 nil=显式集合（含空切片=显式关闭）；ids=nil 回落 legacy 单值
// （工程默认继承链 projects.go/engineerings.go 直补发继续写单值列，零改动）。
func MountsOf(ids []string, legacy *string, enabled bool) []string {
	if !enabled {
		return nil
	}
	if ids != nil {
		return ids
	}
	if legacy != nil && *legacy != "" {
		return []string{*legacy}
	}
	return nil
}
