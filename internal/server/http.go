package server

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"state-maestro/internal/config"
)

// HTTPHandler 返回 HTTP 模式下的路由：
//
//	mcpPath       MCP 端点（Streamable HTTP；token 非空时要求 Authorization: Bearer <token>）
//	/healthz      健康检查（不鉴权）
//
// MCP 端点工作在无状态模式：会话信息全部在 SQLite 里，每个请求独立处理，不依赖 Mcp-Session-Id。
func (s *Server) HTTPHandler(mcpPath, token string) http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s.mcp },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
	)

	mux := http.NewServeMux()
	mux.Handle(mcpPath, bearerAuth(token, mcpHandler))
	mux.HandleFunc(config.HealthPath, s.health)
	if mcpPath != "/" {
		// 其余路径统一提示端点位置，方便排查客户端配置；端点就在根路径时无需提示。
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "not found: MCP endpoint is at "+mcpPath, http.StatusNotFound)
		})
	}
	return mux
}

// bearerAuth 校验 Authorization: Bearer <token>；token 为空表示不鉴权，直接放行。
func bearerAuth(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, credential, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "bearer") ||
			subtle.ConstantTimeCompare([]byte(credential), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="state-maestro"`)
			http.Error(w, "unauthorized: missing or invalid bearer token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// health 报告进程与数据库是否可用；不回显内部错误细节。
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	status, body := http.StatusOK, `{"status":"ok"}`
	if err := s.store.Ping(r.Context()); err != nil {
		status, body = http.StatusServiceUnavailable, `{"status":"unavailable"}`
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(body))
	}
}
