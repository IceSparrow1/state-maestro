package config

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// load 以给定的环境变量执行 Load，返回配置、错误与输出到 output 的文本（用法或报错）。
func load(args []string, env map[string]string) (*Config, error, string) {
	var out bytes.Buffer
	cfg, err := Load(args, func(key string) string { return env[key] }, &out)
	return cfg, err, out.String()
}

func TestLoadDefaults(t *testing.T) {
	cfg, err, _ := load(nil, nil)
	if err != nil {
		t.Fatalf("默认配置加载失败: %v", err)
	}
	want := Config{
		Transport: TransportHTTP,
		Addr:      DefaultAddr,
		DBPath:    DefaultDBPath(),
		MCPPath:   DefaultMCPPath,
		LogLevel:  DefaultLogLevel,
	}
	if *cfg != want {
		t.Errorf("默认配置 = %+v, want %+v", *cfg, want)
	}
	if home, err := os.UserHomeDir(); err != nil || cfg.DBPath != filepath.Join(home, ".state-maestro", "state-maestro.db") {
		t.Errorf("默认数据库路径 = %q, want 用户目录下的 ~/.state-maestro/state-maestro.db", cfg.DBPath)
	}
}

func TestLoadFromEnv(t *testing.T) {
	env := map[string]string{
		EnvTransport: "stdio",
		EnvAddr:      "0.0.0.0:9000",
		EnvDB:        "/data/fsm.db",
		EnvAuthToken: " from-env ",
		EnvMCPPath:   "/fsm",
		EnvLogLevel:  "DEBUG",
	}
	cfg, err, _ := load(nil, env)
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	want := Config{Transport: TransportStdio, Addr: "0.0.0.0:9000", DBPath: "/data/fsm.db", AuthToken: "from-env", MCPPath: "/fsm", LogLevel: "debug"}
	if *cfg != want {
		t.Errorf("配置 = %+v, want %+v", *cfg, want)
	}

	// 空白环境变量视为未设置。
	cfg, err, _ = load(nil, map[string]string{EnvTransport: "   ", EnvAuthToken: "  "})
	if err != nil || cfg.Transport != TransportHTTP || cfg.AuthToken != "" {
		t.Errorf("空白环境变量 = (%+v, %v), want 默认值", cfg, err)
	}
}

// 启动参数用于切换 stdio：flag 优先于环境变量。
func TestLoadFlagsOverrideEnv(t *testing.T) {
	env := map[string]string{EnvTransport: "http", EnvAddr: "0.0.0.0:9000", EnvAuthToken: "from-env"}
	args := []string{"-transport", "stdio", "-db", "/tmp/fsm.db", "-token", "from-flag"}
	cfg, err, _ := load(args, env)
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	want := Config{Transport: TransportStdio, Addr: "0.0.0.0:9000", DBPath: "/tmp/fsm.db", AuthToken: "from-flag",
		MCPPath: DefaultMCPPath, LogLevel: DefaultLogLevel}
	if *cfg != want {
		t.Errorf("配置 = %+v, want %+v", *cfg, want)
	}

	// 双横线写法与等号写法等价。
	cfg2, err, _ := load([]string{"--transport=stdio", "--db=/tmp/fsm.db", "--token=from-flag"}, env)
	if err != nil || *cfg2 != *cfg {
		t.Errorf("配置 = (%+v, %v), want %+v", cfg2, err, *cfg)
	}
}

func TestLoadNormalizesValues(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("取不到用户目录:", err)
	}
	cfg, err, _ := load([]string{"-transport", " STDIO ", "-mcp-path", "fsm/", "-token", " abc "}, map[string]string{EnvDB: "~/data/fsm.db"})
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	want := Config{Transport: TransportStdio, Addr: DefaultAddr, DBPath: filepath.Join(home, "data", "fsm.db"),
		AuthToken: "abc", MCPPath: "/fsm", LogLevel: DefaultLogLevel}
	if *cfg != want {
		t.Errorf("配置 = %+v, want %+v", *cfg, want)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		wantSub string
	}{
		{"transport 非法", []string{"-transport", "grpc"}, nil, "-transport"},
		{"addr 缺少端口", []string{"-addr", "localhost"}, nil, "host:port"},
		{"addr 端口非数字", []string{"-addr", "127.0.0.1:http"}, nil, "端口"},
		{"addr 端口为 0", []string{"-addr", "127.0.0.1:0"}, nil, "端口"},
		{"addr 端口过大", []string{"-addr", "127.0.0.1:65536"}, nil, "端口"},
		{"db 为空", []string{"-db", " "}, nil, "-db"},
		{"mcp-path 与健康检查冲突", []string{"-mcp-path", "/healthz/"}, nil, "healthz"},
		{"log-level 非法", []string{"-log-level", "verbose"}, nil, "-log-level"},
		{"环境变量 transport 非法", nil, map[string]string{EnvTransport: "grpc"}, "-transport"},
		{"位置参数", []string{"http"}, nil, "位置参数"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err, _ := load(tt.args, tt.env)
			if cfg != nil || err == nil {
				t.Fatalf("配置 = %+v, err = %v, want 报错", cfg, err)
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("错误 %q 不包含 %q", err, tt.wantSub)
			}
		})
	}
}

func TestLoadUsageAndFlagErrors(t *testing.T) {
	// -h：输出用法并以 flag.ErrHelp 结束。
	_, err, out := load([]string{"-h"}, nil)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("-h 的错误 = %v, want flag.ErrHelp", err)
	}
	for _, want := range []string{"用法: state-maestro", "-transport", "-addr", "-db", "-token", "-mcp-path", "-log-level", EnvAuthToken} {
		if !strings.Contains(out, want) {
			t.Errorf("用法说明缺少 %q:\n%s", want, out)
		}
	}

	// 未知 flag：报错并输出用法。
	_, err, out = load([]string{"-verbose"}, nil)
	if err == nil || !strings.Contains(out, "用法") {
		t.Errorf("未知 flag 的处理 = (%v, %q)", err, out)
	}

	// token 不会出现在用法文本里（它来自环境变量）。
	_, _, out = load(nil, map[string]string{EnvAuthToken: "s3cret"})
	if strings.Contains(out, "s3cret") {
		t.Error("用法文本泄露了 token")
	}
}

func TestNormalizePath(t *testing.T) {
	tests := map[string]string{
		"/mcp":     "/mcp",
		"mcp":      "/mcp",
		"/mcp/":    "/mcp",
		" /a/b///": "/a/b",
		"":         "/",
		"/":        "/",
	}
	for in, want := range tests {
		if got := normalizePath(in); got != want {
			t.Errorf("normalizePath(%q) = %q, want %q", in, got, want)
		}
	}
}
