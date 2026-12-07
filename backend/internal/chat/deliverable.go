package chat

// REQ-639-9ff3/M447-9ff3 交付卡（124 号 §4.4）：任务绑定会话运行到交付型终态（completed /
// verify_failed / max_iterations）时，取末条助手消息解析交付块——取最后一个 <deliverable> 块
// （JSON，summary ≤2000 字、各列表 ≤50 项）；解析失败走确定性兜底并如实标注 structured=false。
// 落库的助手消息保持原文，任务时间线只显示解析结果。落 task.deliverable（单槽=最近一次交付卡，
// 看板免扫事件）；run.finished 载荷不回填 deliverable（事件先落库后分发，补写不可达——时间线
// 与任务详情读 task.deliverable，实施注记 124 号 §4.4）。

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// 交付块协议上限（124 号 §4.4）。
const (
	deliverableSummaryCap = 2000
	deliverableListCap    = 50
	deliverableFallback   = 500 // 兜底摘要=正文前 500 字
)

// Deliverable 交付卡。
type Deliverable struct {
	RunID      string               `json:"run_id"`
	Summary    string               `json:"summary"`
	Artifacts  []DeliverableArtefct `json:"artifacts"`
	Unfinished []string             `json:"unfinished"`
	Unverified []string             `json:"unverified"`
	// Structured true=模型按交付块协议输出；false=解析失败走兜底（summary=正文前 500 字、
	// artifacts 仅事件来源、unverified 空=模型未申报——前端如实标注）
	Structured bool `json:"structured"`
	// Mark 交付型终态标记：completed 空；verify_failed / max_iterations 如实带入（124 号 §4.4 标记行）
	Mark string `json:"mark,omitempty"`
}

// DeliverableArtefct 产物行（交付块申报 ∪ 本轮 artifact.saved 事件，file_id 可直连存笔记本）。
type DeliverableArtefct struct {
	FileID string `json:"file_id,omitempty"`
	Name   string `json:"name"`
	Path   string `json:"path,omitempty"`
}

// parseArtefctList 交付块 artifacts 逐项容错解析（真实模型常见形状漂移：对象数组〔协议形〕或
// 字符串数组〔仅名字〕）——单项不合形跳过，不因此整体走兜底。
func parseArtefctList(raw []json.RawMessage) []DeliverableArtefct {
	out := make([]DeliverableArtefct, 0, len(raw))
	for _, item := range raw {
		var obj struct {
			FileID string `json:"file_id"`
			Name   string `json:"name"`
			Path   string `json:"path"`
		}
		if err := json.Unmarshal(item, &obj); err == nil {
			if name := strings.TrimSpace(obj.Name); name != "" {
				out = append(out, DeliverableArtefct{FileID: obj.FileID, Name: name, Path: obj.Path})
			}
			continue
		}
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			if name := strings.TrimSpace(s); name != "" {
				out = append(out, DeliverableArtefct{Name: name})
			}
		}
	}
	return out
}

// ExtractDeliverableBlock 取正文中最后一个完整交付块（原文；无块返回空）。
func ExtractDeliverableBlock(text string) string {
	open := "<deliverable>"
	close := "</deliverable>"
	i := strings.LastIndex(text, open)
	if i < 0 {
		return ""
	}
	rest := text[i+len(open):]
	j := strings.Index(rest, close)
	if j < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:j])
}

// truncateRunes 按 rune 截断（协议上限；rune 安全）。
func truncateRunesCap(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n])
}

func cappedList(in []string) []string {
	if in == nil {
		return []string{} // JSON 出 [] 而非 null——前端 .length 直接可读
	}
	if len(in) > deliverableListCap {
		in = in[:deliverableListCap]
	}
	return in
}

// BuildDeliverable 组装交付卡：优先解析末个交付块（structured=true，artifacts=申报 ∪ 事件并集）；
// 无块或解析失败走兜底（structured=false，summary=正文前 500 字、artifacts 仅事件来源、
// unverified 空——前端标「模型未申报」）。runArtifacts=本轮 artifact.saved 事件产物；
// todoUnfinished=会话 todo_json 中未完成项标题；mark=交付型终态标记。
func BuildDeliverable(runID, text string, runArtifacts []DeliverableArtefct, todoUnfinished []string, mark string) *Deliverable {
	if runArtifacts == nil {
		runArtifacts = []DeliverableArtefct{}
	}
	d := &Deliverable{RunID: runID, Artifacts: runArtifacts, Mark: mark}
	if raw := ExtractDeliverableBlock(text); raw != "" {
		var parsed struct {
			Summary    string            `json:"summary"`
			Artifacts  []json.RawMessage `json:"artifacts"`
			Unfinished []string          `json:"unfinished"`
			Unverified []string          `json:"unverified"`
		}
		if err := json.Unmarshal([]byte(raw), &parsed); err == nil && strings.TrimSpace(parsed.Summary) != "" {
			d.Structured = true
			d.Summary = truncateRunesCap(strings.TrimSpace(parsed.Summary), deliverableSummaryCap)
			seen := map[string]bool{}
			for _, a := range parseArtefctList(parsed.Artifacts) {
				key := a.FileID + "|" + a.Name
				if seen[key] {
					continue
				}
				seen[key] = true
				d.Artifacts = append(d.Artifacts, a)
			}
			d.Unfinished = cappedList(parsed.Unfinished)
			d.Unverified = cappedList(parsed.Unverified)
			return d
		}
	}
	// 兜底：正文前 500 字（剥交付块残片——半截块不进摘要）
	fallback := text
	if k := strings.Index(fallback, "<deliverable>"); k >= 0 {
		fallback = fallback[:k]
	}
	fallback = strings.TrimSpace(fallback)
	d.Summary = truncateRunesCap(fallback, deliverableFallback)
	d.Unfinished = cappedList(todoUnfinished)
	d.Unverified = []string{}
	return d
}

// ParseArtifactSavedEvents 从 artifact.saved 事件载荷提取产物行（时间线运行卡并集来源）。
func ParseArtifactSavedEvents(payloads []string) []DeliverableArtefct {
	var out []DeliverableArtefct
	for _, p := range payloads {
		var d struct {
			FileID string `json:"file_id"`
			Name   string `json:"name"`
			Path   string `json:"path"`
		}
		if json.Unmarshal([]byte(p), &d) != nil || strings.TrimSpace(d.Name) == "" {
			continue
		}
		out = append(out, DeliverableArtefct{FileID: d.FileID, Name: d.Name, Path: d.Path})
	}
	return out
}

// TodoUnfinishedTitles 会话 todo_json（REQ-202：[{title,status}]）中未完成项标题。
func TodoUnfinishedTitles(todoJSON string) []string {
	if strings.TrimSpace(todoJSON) == "" {
		return nil
	}
	var arr []struct {
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	if json.Unmarshal([]byte(todoJSON), &arr) != nil {
		return nil
	}
	var out []string
	for _, it := range arr {
		if strings.TrimSpace(it.Title) != "" && it.Status != "done" {
			out = append(out, it.Title)
		}
	}
	return out
}
