package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"state-maestro/internal/config"
	"state-maestro/internal/store"
)

const listToolsBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

// httpResult 是一次原始 HTTP 请求的结果。
type httpResult struct {
	status int
	header http.Header
	body   string
}

// request 以原始 HTTP 访问 MCP 端点：按 Streamable HTTP 规范带上 Content-Type 与 Accept，可追加额外请求头。
func request(t *testing.T, method, url, body string, extra map[string]string) httpResult {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	raw, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return httpResult{status: res.StatusCode, header: res.Header, body: string(raw)}
}

func (r httpResult) listsTools() bool {
	return strings.Contains(r.body, `"fsm_transition"`)
}

// 验收场景：Streamable HTTP 传输，供外部 Bot Team App 与其他 Agent 跨端连接。
func TestHTTPClientEndToEnd(t *testing.T) {
	rig, _ := newHTTPRig(t, "/mcp", "s3cret")

	res, err := rig.cs.ListTools(testCtx, nil)
	if err != nil || len(res.Tools) != 5 {
		t.Fatalf("ListTools = (%d 个工具, %v), want 5", len(res.Tools), err)
	}

	id := rig.createTask("shop", "feature/login")
	got := rig.fire(id, "START_DESIGN", "开始设计")
	assertView(t, got.stateView, "DESIGNING", "DISPATCH_BOT", "designer")

	msg := rig.fails("ILLEGAL_TRANSITION", "fsm_transition", map[string]any{"task_id": id, "event": "CODE_SUBMITTED", "summary": "x"})
	if !strings.Contains(msg, "可用事件") {
		t.Errorf("错误未列出可用事件: %s", msg)
	}
	var traj trajectoryResult
	rig.ok("fsm_get_trajectory", map[string]any{"task_id": id}, &traj)
	if traj.Total != 1 {
		t.Errorf("轨迹总数 = %d, want 1", traj.Total)
	}
}

// 验收场景：可选的 Bearer Token 鉴权。
func TestHTTPBearerAuth(t *testing.T) {
	_, ts := newHTTPRig(t, "/mcp", "s3cret")

	tests := []struct {
		name       string
		authHeader string
		wantStatus int
	}{
		{"缺少 Token", "", http.StatusUnauthorized},
		{"错误的 Token", "Bearer wrong", http.StatusUnauthorized},
		{"错误的 scheme", "Basic s3cret", http.StatusUnauthorized},
		{"正确的 Token", "Bearer s3cret", http.StatusOK},
		{"scheme 大小写不敏感", "bearer s3cret", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := request(t, http.MethodPost, ts.URL+"/mcp", listToolsBody, map[string]string{"Authorization": tt.authHeader})
			if got.status != tt.wantStatus {
				t.Fatalf("状态码 = %d, want %d（响应: %s）", got.status, tt.wantStatus, got.body)
			}
			if tt.wantStatus == http.StatusUnauthorized {
				// 未鉴权的响应不泄露数据，并按规范带 WWW-Authenticate。
				if got.header.Get("WWW-Authenticate") == "" || got.listsTools() {
					t.Errorf("未鉴权响应异常: WWW-Authenticate = %q, 响应 = %s", got.header.Get("WWW-Authenticate"), got.body)
				}
				return
			}
			if !got.listsTools() {
				t.Errorf("鉴权通过后未返回工具列表: %s", got.body)
			}
		})
	}
}

func TestHTTPWithoutTokenIsOpen(t *testing.T) {
	_, ts := newHTTPRig(t, "/mcp", "")
	if got := request(t, http.MethodPost, ts.URL+"/mcp", listToolsBody, nil); got.status != http.StatusOK || !got.listsTools() {
		t.Errorf("未配置 token 时应放行: 状态码 = %d, 响应 = %s", got.status, got.body)
	}
}

// 无状态 + JSON 响应：不需要 initialize 握手与 Mcp-Session-Id，响应体是普通 JSON。
func TestHTTPStatelessJSONResponse(t *testing.T) {
	_, ts := newHTTPRig(t, "/mcp", "s3cret")
	got := request(t, http.MethodPost, ts.URL+"/mcp", listToolsBody, map[string]string{"Authorization": "Bearer s3cret"})

	if ct := got.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if strings.HasPrefix(strings.TrimSpace(got.body), "event:") {
		t.Errorf("响应是 SSE 而不是 JSON: %s", got.body)
	}
	if !strings.Contains(got.body, `"jsonrpc":"2.0"`) || !got.listsTools() {
		t.Errorf("响应不是预期的 JSON-RPC 结果: %s", got.body)
	}
	if sid := got.header.Get("Mcp-Session-Id"); sid != "" {
		t.Errorf("无状态端点不应下发会话标识: %q", sid)
	}
}

func TestHTTPRejectsBadRequests(t *testing.T) {
	_, ts := newHTTPRig(t, "/mcp", "")
	endpoint := ts.URL + "/mcp"

	// Streamable HTTP 规范要求 Accept 同时声明两种媒体类型。
	req, _ := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(listToolsBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("Accept 缺少 text/event-stream 时状态码 = %d, want 400", res.StatusCode)
	}

	// 无状态端点不提供独立 SSE 流，也不需要会话终止。
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		if got := request(t, method, endpoint, "", nil); got.status != http.StatusMethodNotAllowed {
			t.Errorf("%s /mcp 状态码 = %d, want 405", method, got.status)
		}
	}
}

func TestMCPPathIsConfigurable(t *testing.T) {
	_, ts := newHTTPRig(t, "/fsm", "")

	if got := request(t, http.MethodPost, ts.URL+"/fsm", listToolsBody, nil); got.status != http.StatusOK || !got.listsTools() {
		t.Errorf("自定义路径 /fsm 不可用: 状态码 = %d, 响应 = %s", got.status, got.body)
	}
	if got := request(t, http.MethodPost, ts.URL+"/mcp", listToolsBody, nil); got.status != http.StatusNotFound || !strings.Contains(got.body, "/fsm") {
		t.Errorf("未配置的路径应返回 404 并提示端点位置: 状态码 = %d, 响应 = %s", got.status, got.body)
	}
}

func TestMCPPathAtRoot(t *testing.T) {
	_, ts := newHTTPRig(t, "/", "")
	if got := request(t, http.MethodPost, ts.URL+"/", listToolsBody, nil); got.status != http.StatusOK || !got.listsTools() {
		t.Errorf("端点设在根路径时不可用: 状态码 = %d, 响应 = %s", got.status, got.body)
	}
}

func TestHealth(t *testing.T) {
	rig, ts := newHTTPRig(t, "/mcp", "s3cret") // 配置了 token，但健康检查不鉴权

	if got := request(t, http.MethodGet, ts.URL+config.HealthPath, "", nil); got.status != http.StatusOK || strings.TrimSpace(got.body) != `{"status":"ok"}` {
		t.Errorf("GET /healthz = (%d, %s)", got.status, got.body)
	}
	if got := request(t, http.MethodHead, ts.URL+config.HealthPath, "", nil); got.status != http.StatusOK || got.body != "" {
		t.Errorf("HEAD /healthz = (%d, %q), want 200 且无响应体", got.status, got.body)
	}
	if got := request(t, http.MethodPost, ts.URL+config.HealthPath, "", nil); got.status != http.StatusMethodNotAllowed {
		t.Errorf("POST /healthz 状态码 = %d, want 405", got.status)
	}

	// 数据库不可用时报告 503，且不回显内部错误。
	if err := rig.store.Close(); err != nil {
		t.Fatal(err)
	}
	if got := request(t, http.MethodGet, ts.URL+config.HealthPath, "", nil); got.status != http.StatusServiceUnavailable || strings.TrimSpace(got.body) != `{"status":"unavailable"}` {
		t.Errorf("数据库关闭后 GET /healthz = (%d, %s), want 503", got.status, got.body)
	}
}

// 列表字段为空时，线上字节是 [] 而不是 null，与 outputSchema 的纯 array 声明一致。
func TestHTTPEmptyListsAreEmptyArrays(t *testing.T) {
	rig, ts := newHTTPRig(t, "/mcp", "")

	// assertEmpty 以原始 JSON-RPC 调用工具，要求结构化内容里的 field 是 []。
	assertEmpty := func(tool, field, args string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": json.RawMessage(args)},
		})
		if err != nil {
			t.Fatal(err)
		}
		raw := request(t, http.MethodPost, ts.URL+"/mcp", string(body), nil)
		var res struct {
			Error  *json.RawMessage `json:"error"`
			Result struct {
				IsError           bool                       `json:"isError"`
				StructuredContent map[string]json.RawMessage `json:"structuredContent"`
				Content           []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(raw.body), &res); err != nil {
			t.Fatalf("%s %s: 状态码 %d，响应不是合法 JSON: %v\n%s", tool, args, raw.status, err, raw.body)
		}
		if raw.status != http.StatusOK || res.Error != nil || res.Result.IsError {
			t.Fatalf("%s %s: 调用失败，状态码 %d，响应 %s", tool, args, raw.status, raw.body)
		}
		if got := string(res.Result.StructuredContent[field]); got != "[]" {
			t.Errorf("%s %s: structuredContent.%s = %s, want []", tool, args, field, got)
		}
		// 文本内容是同一份 JSON，也不能出现 null。
		if strings.Contains(res.Result.Content[0].Text, `"`+field+`":null`) {
			t.Errorf("%s %s: 文本内容里的 %s 是 null: %s", tool, args, field, res.Result.Content[0].Text)
		}
	}

	// 空库的看板。
	assertEmpty("fsm_list_tasks", "tasks", `{}`)

	// 有任务但过滤后无匹配，或任务还没有任何轨迹。
	id := rig.createTask("shop", "wt")
	assertEmpty("fsm_list_tasks", "tasks", `{"project":"none"}`)
	assertEmpty("fsm_list_tasks", "tasks", `{"state":"DONE"}`)
	assertEmpty("fsm_get_trajectory", "items", `{"task_id":"`+id+`"}`)
	assertEmpty("fsm_get_trajectory", "items", `{"task_id":"`+id+`","order":"desc","limit":5}`)
}

// RunHTTP 是 main 使用的真实启动路径：监听、服务请求、随 ctx 取消优雅退出。
func TestRunHTTPLifecycle(t *testing.T) {
	st := newTestStore(t)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()

	cfg := &config.Config{Transport: config.TransportHTTP, Addr: addr, MCPPath: "/mcp"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(testCtx)
	done := make(chan error, 1)
	go func() { done <- RunHTTP(ctx, New(st, logger), cfg, logger) }()

	// 等待服务就绪。
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, err := http.Get("http://" + addr + config.HealthPath)
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("服务未在 5 秒内就绪: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 同一地址重复启动会立即报错，而不是静默失败。
	dupCtx, dupCancel := context.WithCancel(testCtx)
	defer dupCancel()
	select {
	case err := <-startRunHTTP(dupCtx, st, cfg, logger):
		if err == nil {
			t.Error("重复监听同一地址应返回错误")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("重复监听未在 5 秒内报错")
	}

	// 经真实的 Streamable HTTP 客户端调用工具。
	rig := &testRig{t: t, store: st}
	rig.cs = connect(t, &mcp.StreamableClientTransport{Endpoint: "http://" + addr + "/mcp", DisableStandaloneSSE: true})
	var created stateView
	rig.ok("fsm_create", map[string]any{"project": "shop", "worktree": "wt", "worktree_path": "/repo/wt"}, &created)
	assertView(t, created, "CREATED", "DISPATCH_BOT", "designer")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ctx 取消后 RunHTTP 返回错误: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消后 RunHTTP 未在 5 秒内退出")
	}
}

// startRunHTTP 在后台启动 RunHTTP，返回其结束信号的通道。
func startRunHTTP(ctx context.Context, st *store.Store, cfg *config.Config, logger *slog.Logger) <-chan error {
	done := make(chan error, 1)
	go func() { done <- RunHTTP(ctx, New(st, logger), cfg, logger) }()
	return done
}
