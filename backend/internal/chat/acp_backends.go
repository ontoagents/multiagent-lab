package chat

// REQ-635-ed8b/M443①②：通用 ACP 后端同步——连接器 kind=acp → 通用 ACP 后端实例注册
// 进推理后端注册表（幂等：已注册同名跳过；连接器删除后后端残留无害——Known() 缺失即不路由）。
// 凭据态 env 经 Box 解密注入进程环境（不进 LLM 上下文，REQ-427 口径）；命令/参数配置不进提示词。
// 第二目标真机往返（OpenCode 等）随环境窗口——未实测能力行如实标「未验证」（123 号 §4.9②）。

import (
	"encoding/json"
	"log"

	"github.com/ontoagents/ontoagents/backend/internal/inference"
	"github.com/ontoagents/ontoagents/backend/internal/secrets"
	"github.com/ontoagents/ontoagents/backend/internal/store"
)

// SyncACPBackends 连接器 kind=acp → 注册表同步（启动与「重新探测」双入口；幂等）。
func SyncACPBackends(reg *inference.Registry, st *store.Store, box *secrets.Box) {
	if reg == nil || st == nil {
		return
	}
	conns, err := st.ListConnectors()
	if err != nil {
		log.Printf("[chat] sync acp backends: list connectors: %v", err)
		return
	}
	for _, c := range conns {
		if c.Kind != store.ConnectorKindACP {
			continue
		}
		if reg.Known(c.Name) {
			continue // 幂等：同名已注册（启动重复调用/多连接器重名以先到者为准）
		}
		cfg := inference.ACPBackendConfig{Name: c.Name}
		var ok bool
		if cfg.Command, ok = c.Config["command"].(string); !ok || cfg.Command == "" {
			log.Printf("[chat] acp 连接器 %s 缺 command 配置，未注册", c.Name)
			continue
		}
		if raw, has := c.Config["args"]; has {
			if arr, jerr := json.Marshal(raw); jerr == nil {
				_ = json.Unmarshal(arr, &cfg.Args)
			}
		}
		if raw, has := c.Config["version_args"]; has {
			if arr, jerr := json.Marshal(raw); jerr == nil {
				_ = json.Unmarshal(arr, &cfg.VersionArgs)
			}
		}
		if len(c.CredentialsEncrypted) > 0 && box != nil {
			plain, derr := box.Decrypt(c.CredentialsEncrypted)
			if derr != nil {
				log.Printf("[chat] acp 连接器 %s 凭据解密失败，env 不注入: %v", c.Name, derr)
			} else {
				var envMap map[string]string
				if jerr := json.Unmarshal([]byte(plain), &envMap); jerr == nil {
					cfg.Env = envMap
				}
			}
		}
		b, berr := inference.NewGenericACPBackend(cfg)
		if berr != nil {
			log.Printf("[chat] acp 连接器 %s 后端构造失败: %v", c.Name, berr)
			continue
		}
		reg.Register(b) // 覆盖式注册（同名以最新构造为准——连接器配置变更经重新探测同步）
		log.Printf("[chat] 通用 ACP 后端已注册: %s（command=%s）", c.Name, cfg.Command)
	}
}
