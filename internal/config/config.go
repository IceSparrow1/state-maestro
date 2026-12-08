// Package config 负责启动参数与环境变量的解析，优先级：命令行 flag > 环境变量 > 默认值。
package config

import (
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Config 是 StateMaestro 的全部启动配置。
type Config struct {
	// Transport 是传输协议：http（Streamable HTTP）或 stdio。
	Transport string
	// Addr 是 HTTP 监听地址。
	Addr string
	// DBPath 是 SQLite 数据库文件路径。
	DBPath string
	// AuthToken 是 HTTP 模式的 Bearer Token；为空表示不鉴权。
	AuthToken string
	// MCPPath 是 HTTP 模式下 MCP 端点的路径。
	MCPPath string
	// LogLevel 是日志级别：debug | info | warn | error。
	LogLevel string
}

// 传输协议取值。
const (
	TransportHTTP  = "http"
	TransportStdio = "stdio"
)

// 环境变量名；未设置时取默认值。
const (
	EnvTransport = "STATE_MAESTRO_TRANSPORT"
	EnvAddr      = "STATE_MAESTRO_ADDR"
	EnvDB        = "STATE_MAESTRO_DB"
	EnvAuthToken = "STATE_MAESTRO_AUTH_TOKEN"
	EnvMCPPath   = "STATE_MAESTRO_MCP_PATH"
	EnvLogLevel  = "STATE_MAESTRO_LOG_LEVEL"
)

const (
	DefaultAddr    = "127.0.0.1:8765"
	DefaultMCPPath = "/mcp"
	// HealthPath 是 HTTP 模式下健康检查端点的路径（不鉴权）。
	HealthPath = "/healthz"

	DefaultLogLevel = "info"
)

var logLevels = []string{"debug", "info", "warn", "error"}

// DefaultDBPath 返回默认数据库路径 ~/.state-maestro/state-maestro.db。
// 默认值放在用户目录下，是为了不被 stdio 模式下 MCP 客户端的任意工作目录污染。
func DefaultDBPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "state-maestro.db"
	}
	return filepath.Join(home, ".state-maestro", "state-maestro.db")
}

// Load 解析启动参数 args（不含程序名）；getenv 传入 os.Getenv，output 接收用法与报错信息。
func Load(args []string, getenv func(string) string, output io.Writer) (*Config, error) {
	var transport, addr, db, token, mcpPath, logLevel string
	fs := flag.NewFlagSet("state-maestro", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.Usage = func() {
		fmt.Fprintf(output, "StateMaestro：多 Agent 协作的 FSM 状态编排 MCP Server\n\n用法: state-maestro [flags]\n\n"+
			"每个 flag 都可用环境变量设置默认值（%s、%s、%s、%s、%s、%s），命令行 flag 优先：\n",
			EnvTransport, EnvAddr, EnvDB, EnvAuthToken, EnvMCPPath, EnvLogLevel)
		fs.PrintDefaults()
	}
	fs.StringVar(&transport, "transport", fromEnv(getenv, EnvTransport, TransportHTTP), "传输协议：http | stdio")
	fs.StringVar(&addr, "addr", fromEnv(getenv, EnvAddr, DefaultAddr), "HTTP 监听地址 host:port")
	fs.StringVar(&db, "db", fromEnv(getenv, EnvDB, DefaultDBPath()), "SQLite 数据库文件路径")
	fs.StringVar(&token, "token", strings.TrimSpace(getenv(EnvAuthToken)), "HTTP 模式的 Bearer Token；为空表示不鉴权")
	fs.StringVar(&mcpPath, "mcp-path", fromEnv(getenv, EnvMCPPath, DefaultMCPPath), "HTTP 模式下 MCP 端点路径")
	fs.StringVar(&logLevel, "log-level", fromEnv(getenv, EnvLogLevel, DefaultLogLevel), "日志级别：debug | info | warn | error")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("不接受位置参数: %s", strings.Join(fs.Args(), " "))
	}

	cfg := &Config{
		Transport: strings.ToLower(strings.TrimSpace(transport)),
		Addr:      strings.TrimSpace(addr),
		DBPath:    expandHome(strings.TrimSpace(db)),
		AuthToken: strings.TrimSpace(token),
		MCPPath:   normalizePath(mcpPath),
		LogLevel:  strings.ToLower(strings.TrimSpace(logLevel)),
	}
	switch cfg.Transport {
	case TransportHTTP, TransportStdio:
	default:
		return nil, fmt.Errorf("-transport 只能是 %s 或 %s（收到 %q）", TransportHTTP, TransportStdio, cfg.Transport)
	}
	_, port, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("-addr 需为 host:port 形式（收到 %q）", cfg.Addr)
	}
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return nil, fmt.Errorf("-addr 的端口非法（收到 %q）", port)
	}
	if cfg.DBPath == "" {
		return nil, fmt.Errorf("-db 不能为空")
	}
	if cfg.MCPPath == HealthPath {
		return nil, fmt.Errorf("-mcp-path 不能是保留的 %s", HealthPath)
	}
	if !slices.Contains(logLevels, cfg.LogLevel) {
		return nil, fmt.Errorf("-log-level 只能是 %s（收到 %q）", strings.Join(logLevels, " | "), cfg.LogLevel)
	}
	return cfg, nil
}

// fromEnv 返回环境变量的非空值，否则返回 def。
func fromEnv(getenv func(string) string, key, def string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return def
}

// expandHome 把路径开头的 ~ 展开为用户目录；shell 不会替环境变量或 JSON 配置里的 ~ 做这件事。
func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
	}
	return path
}

// normalizePath 规范化 HTTP 端点路径：补上前导 /，去掉末尾 /（根路径除外）。
func normalizePath(p string) string {
	p = strings.TrimSpace(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}
