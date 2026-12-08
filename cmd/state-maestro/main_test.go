package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var binPath string

// TestMain 构建一次真实的可执行文件，供进程级端到端测试使用。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "state-maestro-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "创建临时目录失败:", err)
		os.Exit(1)
	}
	binPath = filepath.Join(dir, "state-maestro")
	if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "构建被测程序失败: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// newCommand 构造被测程序的命令但尚未启动。环境变量里剔除 STATE_MAESTRO_*，再追加 env，避免宿主机配置干扰测试。
// 返回的 stderr 缓冲区只能在进程退出后读取。
func newCommand(t *testing.T, env []string, args ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "STATE_MAESTRO_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr // stdout 不在这里设置：stdio 模式下它是协议通道，归 SDK 的管道所有
	t.Cleanup(func() {
		// 测试失败时兜底，避免遗留进程。
		if cmd.Process != nil && cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	return cmd, &stderr
}

// startServer 拉起被测程序；stdio 模式下进程由 SDK 的命令传输启动，不要用它。
func startServer(t *testing.T, env []string, args ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd, stderr := newCommand(t, env, args...)
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动 %s: %v", binPath, err)
	}
	return cmd, stderr
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func waitHealthy(t *testing.T, base string, cmd *exec.Cmd, stderr *bytes.Buffer) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		res, err := http.Get(base + "/healthz")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return
			}
		}
		if cmd.ProcessState != nil { // 进程已退出
			t.Fatalf("服务启动失败，stderr:\n%s", stderr.String())
		}
		if time.Now().After(deadline) {
			t.Fatalf("服务未在 15 秒内就绪: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// callTool 调用工具并把结构化结果解码到 out；工具返回 isError 时返回其中的错误文本。
func callTool(ctx context.Context, cs *mcp.ClientSession, name string, args any, out any) error {
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err
	}
	if res.IsError {
		var text strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				text.WriteString(tc.Text)
			}
		}
		return errors.New(text.String())
	}
	if out == nil {
		return nil
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

type taskState struct {
	TaskID   string `json:"task_id"`
	State    string `json:"state"`
	Action   string `json:"action"`
	NextBot  string `json:"next_bot"`
	Sequence int    `json:"seq"`
}

// 验收场景：通过启动参数切换 stdio 模式，方便本地调试；客户端关闭 stdin 后服务正常退出。
func TestStdioEndToEnd(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "nested", "fsm.db")
	cmd, stderr := newCommand(t, nil, "-transport", "stdio", "-db", dbPath)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "stdio-client", Version: "0.0.0"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("经 stdio 连接失败: %v", err)
	}

	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 5 {
		t.Fatalf("ListTools = (%d 个工具, %v), want 5", len(tools.Tools), err)
	}

	var created taskState
	err = callTool(ctx, cs, "fsm_create", map[string]any{
		"project": "shop", "worktree": "feature/login", "worktree_path": "/repo/feature-login",
	}, &created)
	if err != nil {
		t.Fatalf("fsm_create: %v", err)
	}
	if created.State != "CREATED" || created.Action != "DISPATCH_BOT" || created.NextBot != "designer" {
		t.Errorf("创建结果 = %+v", created)
	}

	var moved taskState
	err = callTool(ctx, cs, "fsm_transition", map[string]any{
		"task_id": created.TaskID, "event": "START_DESIGN", "summary": "开始设计",
	}, &moved)
	if err != nil {
		t.Fatalf("fsm_transition: %v", err)
	}
	if moved.State != "DESIGNING" || moved.Sequence != 1 {
		t.Errorf("迁移结果 = %+v", moved)
	}

	err = callTool(ctx, cs, "fsm_transition", map[string]any{
		"task_id": created.TaskID, "event": "CODE_SUBMITTED", "summary": "x",
	}, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "[ILLEGAL_TRANSITION]") {
		t.Errorf("非法迁移的错误 = %v, want [ILLEGAL_TRANSITION]", err)
	}

	// 关闭 stdin 即关闭会话：服务应正常退出。
	if err := cs.Close(); err != nil {
		t.Fatalf("关闭会话: %v", err)
	}
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("退出码 = %d, want 0；stderr:\n%s", code, stderr.String())
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Errorf("数据库未创建在指定路径: %v", err)
	}
	if logText := stderr.String(); !strings.Contains(logText, "transport=stdio") {
		t.Errorf("启动日志未写入 stderr: %q", logText)
	}
}

// 验收场景：以 Streamable HTTP 模式启动，环境变量配置地址与鉴权 Token，SIGTERM 后优雅退出。
func TestHTTPEndToEnd(t *testing.T) {
	addr := freeAddr(t)
	dbPath := filepath.Join(t.TempDir(), "fsm.db")
	cmd, stderr := startServer(t,
		[]string{"STATE_MAESTRO_ADDR=" + addr, "STATE_MAESTRO_AUTH_TOKEN=s3cret"},
		"-transport", "http", "-db", dbPath,
	)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	base := "http://" + addr
	waitHealthy(t, base, cmd, stderr)

	// 鉴权：缺少或错误的 Token 被拒绝，正确的 Token 放行。
	post := func(token string) int {
		req, _ := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /mcp: %v", err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := post(""); got != http.StatusUnauthorized {
		t.Errorf("未带 Token 的状态码 = %d, want 401", got)
	}
	if got := post("wrong"); got != http.StatusUnauthorized {
		t.Errorf("错误 Token 的状态码 = %d, want 401", got)
	}
	if got := post("s3cret"); got != http.StatusOK {
		t.Errorf("正确 Token 的状态码 = %d, want 200", got)
	}

	// 外部 MCP 客户端经 HTTP 接入并完成一次迁移。
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "http-client", Version: "0.0.0"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{
			Endpoint:             base + "/mcp",
			HTTPClient:           &http.Client{Transport: bearerTransport{token: "s3cret"}},
			DisableStandaloneSSE: true,
		}, nil)
	if err != nil {
		t.Fatalf("经 HTTP 连接失败: %v", err)
	}
	var created taskState
	if err := callTool(ctx, cs, "fsm_create", map[string]any{
		"project": "shop", "worktree": "wt", "worktree_path": "/repo/wt",
	}, &created); err != nil {
		t.Fatalf("fsm_create: %v", err)
	}
	if err := callTool(ctx, cs, "fsm_transition", map[string]any{
		"task_id": created.TaskID, "event": "START_DESIGN", "summary": "开始设计",
	}, nil); err != nil {
		t.Fatalf("fsm_transition: %v", err)
	}
	var got taskState
	if err := callTool(ctx, cs, "fsm_get_state", map[string]any{"task_id": created.TaskID}, &got); err != nil {
		t.Fatalf("fsm_get_state: %v", err)
	}
	if got.State != "DESIGNING" {
		t.Errorf("state = %s, want DESIGNING", got.State)
	}
	cs.Close()

	// SIGTERM：优雅退出。
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("服务未正常退出: %v；stderr:\n%s", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SIGTERM 后 10 秒内未退出")
	}
	logText := stderr.String()
	if !strings.Contains(logText, "auth=true") || strings.Contains(logText, "s3cret") {
		t.Errorf("启动日志异常（应标明已启用鉴权，且不得出现 Token）: %q", logText)
	}
	if stdout.Len() != 0 {
		t.Errorf("HTTP 模式下不应有输出写到 stdout: %q", stdout.String())
	}
}

// bearerTransport 给每个请求加上 Authorization: Bearer <token>。
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	if b.base == nil {
		return http.DefaultTransport.RoundTrip(clone)
	}
	return b.base.RoundTrip(clone)
}

func TestStartupErrorsAndHelp(t *testing.T) {
	// 配置非法：退出码 1，并在 stderr 说明原因。
	out, err := exec.Command(binPath, "-transport", "bogus").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "-transport") {
		t.Errorf("非法配置的输出 = (%v, %q), want 非零退出并提示 -transport", err, out)
	}

	// -h：退出码 0 并输出用法。
	out, err = exec.Command(binPath, "-h").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "用法") {
		t.Errorf("-h 的输出 = (%v, %q)", err, out)
	}
}

func TestRunReportsConfigErrors(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"-addr", "no-port"}, func(string) string { return "" }, &out); err == nil {
		t.Error("非法配置应返回错误")
	}
	// -h 不算错误：用法已输出，run 返回 nil。
	if err := run([]string{"-h"}, func(string) string { return "" }, &out); err != nil {
		t.Errorf("-h 的错误 = %v, want nil", err)
	}
	if !strings.Contains(out.String(), "用法") {
		t.Errorf("未输出用法: %q", out.String())
	}
}

func TestNewLoggerFallsBackToInfo(t *testing.T) {
	var out bytes.Buffer
	logger := newLogger(&out, "verbose") // 非法级别：退回 info
	if !logger.Enabled(context.Background(), slog.LevelInfo) || logger.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("非法级别应退回 info")
	}
	if logger = newLogger(&out, "debug"); !logger.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("debug 级别未生效")
	}
	if logger = newLogger(io.Discard, "warn"); logger.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("warn 级别下 info 不应输出")
	}

	// SDK 日志器：平时只保留 warn 以上，debug 时全部放开。
	sdk := newSDKLogger(io.Discard, "info")
	if sdk.Enabled(context.Background(), slog.LevelInfo) || !sdk.Enabled(context.Background(), slog.LevelWarn) {
		t.Error("info 级别下 SDK 日志应只保留 warn 以上")
	}
	if sdk = newSDKLogger(io.Discard, "debug"); !sdk.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("debug 级别下 SDK 日志应全部放开")
	}
}
