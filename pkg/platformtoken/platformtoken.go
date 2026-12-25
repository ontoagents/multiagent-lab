// Package platformtoken REQ-209 卫星出站凭证透传：ontology-service / runtime-manager
// 出站调用主平台 /api/*（模型代理、embedding 代理、运行档反代、companion 归属解析）时
// 按 PLATFORM_TOKEN env 附加 X-Platform-Token 凭证——容器/远程部署下调用源非回环，
// backend accessAuth（cmd/backend/access.go）对 /api/* 要求凭证；loopback 直连豁免语义
// 不变，本机开发 PLATFORM_TOKEN 未设置/空 = 不附加，零行为变化。
package platformtoken

import (
	"net/http"
	"os"
	"strings"
)

// Token 平台准入凭证（PLATFORM_TOKEN env，与 backend accessToken 同名同源；空=未启用）。
func Token() string { return strings.TrimSpace(os.Getenv("PLATFORM_TOKEN")) }

// Attach 出站请求附加平台凭证（token 未设置时原样透传）。凭证走 X-Platform-Token 头——
// 与 backend presentedToken 三来源之一对齐，不占用 Authorization（卫星→平台间无其他
// Bearer 语义）。
func Attach(r *http.Request) *http.Request {
	if t := Token(); t != "" {
		r.Header.Set("X-Platform-Token", t)
	}
	return r
}
