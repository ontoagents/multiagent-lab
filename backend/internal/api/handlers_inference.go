package api

// handlers_inference.go M13/D-O13（方案 §8/§6.16）：推理后端探测清单端点。
// REQ-670：托管安装端点（单二进制形态一键安装/卸载——异步下载不进请求链）。

import (
	"net/http"

	"github.com/ontoagents/ontoagents/backend/internal/chat"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// listInferenceBackends GET /api/inference-backends：全部后端状态（探测结果 10min TTL 缓存）。
func (s *Server) listInferenceBackends(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"backends": s.Chat.Inference.List(r.Context(), false)})
}

// reprobeInferenceBackends POST /api/inference-backends/reprobe：忽略缓存重新探测。
// REQ-635-ed8b/M443①：探测前先同步连接器 kind=acp 的通用 ACP 后端（连接器保存后点本端点即生效）。
func (s *Server) reprobeInferenceBackends(w http.ResponseWriter, r *http.Request) {
	chat.SyncACPBackends(s.Chat.Inference, s.Chat.Store, s.Box)
	writeJSON(w, http.StatusOK, map[string]any{"backends": s.Chat.Inference.List(r.Context(), true)})
}

// installInferenceBackend POST /api/inference-backends/{name}/install：REQ-670 托管安装
//（单二进制形态；异步执行即返 202，进度随 GET 清单透出）。
func (s *Server) installInferenceBackend(w http.ResponseWriter, r *http.Request) {
	info, err := s.Chat.Inference.Install(r.PathValue("name"))
	if err != nil {
		writeErr(w, &store.HTTPError{Status: http.StatusConflict, Msg: "托管安装未启动：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"install": info})
}

// uninstallInferenceBackend DELETE /api/inference-backends/{name}/install：REQ-670 卸载托管安装。
func (s *Server) uninstallInferenceBackend(w http.ResponseWriter, r *http.Request) {
	if err := s.Chat.Inference.Uninstall(r.PathValue("name")); err != nil {
		writeErr(w, &store.HTTPError{Status: http.StatusConflict, Msg: "卸载未执行：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
