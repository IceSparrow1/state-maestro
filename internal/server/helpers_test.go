package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"state-maestro/internal/store"
)

var testCtx = context.Background()

// testRig 用内存传输把一个真实 MCP 客户端接到真实服务上，底层是临时文件数据库。
type testRig struct {
	t     *testing.T
	cs    *mcp.ClientSession
	store *store.Store
}

// newTestStore 打开临时文件数据库，并注入逐毫秒递增的时钟，使 updated_at 严格递增、看板排序可预期。
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(testCtx, filepath.Join(t.TempDir(), "fsm.db"))
	if err != nil {
		t.Fatalf("打开测试数据库: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	tick := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	st.SetClock(func() time.Time {
		tick = tick.Add(time.Millisecond)
		return tick
	})
	return st
}

// newRig 经内存传输把一个真实 MCP 客户端接到真实服务上。
func newRig(t *testing.T) *testRig {
	t.Helper()
	st := newTestStore(t)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	ss, err := New(st, nil).mcp.Connect(testCtx, serverTransport, nil)
	if err != nil {
		t.Fatalf("连接服务端: %v", err)
	}
	t.Cleanup(func() { ss.Close() })
	return &testRig{t: t, cs: connect(t, clientTransport), store: st}
}

// newHTTPRig 起一个真实的 HTTP 服务，并让 MCP 客户端带 Bearer Token 经 Streamable HTTP 接入。
func newHTTPRig(t *testing.T, mcpPath, token string) (*testRig, *httptest.Server) {
	t.Helper()
	st := newTestStore(t)
	ts := httptest.NewServer(New(st, nil).HTTPHandler(mcpPath, token))
	t.Cleanup(ts.Close)

	client := &http.Client{}
	if token != "" {
		client.Transport = bearerTransport{token: token, base: http.DefaultTransport}
	}
	transport := &mcp.StreamableClientTransport{
		Endpoint:             ts.URL + mcpPath,
		HTTPClient:           client,
		DisableStandaloneSSE: true,
	}
	return &testRig{t: t, cs: connect(t, transport), store: st}, ts
}

// bearerTransport 给每个请求加上 Authorization: Bearer <token>。
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(clone)
}

func connect(t *testing.T, transport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.0"}, nil).
		Connect(testCtx, transport, nil)
	if err != nil {
		t.Fatalf("连接 MCP 服务: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call 调用工具并把结构化结果解码到 out（可为 nil）；工具返回 isError 时，返回值是其中的错误文本。
func (r *testRig) call(name string, args any, out any) error {
	r.t.Helper()
	res, err := r.cs.CallTool(testCtx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		r.t.Fatalf("%s 协议层失败: %v", name, err)
	}
	if res.IsError {
		return errors.New(resultText(res))
	}
	if out == nil {
		return nil
	}
	if res.StructuredContent == nil {
		r.t.Fatalf("%s 未返回 structuredContent", name)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		r.t.Fatalf("%s 的 structuredContent 无法编码: %v", name, err)
	}
	// 解码到全新零值：encoding/json 往已有 map 解码时会保留旧键，复用结构体会造成串扰。
	fresh := reflect.New(reflect.TypeOf(out).Elem()).Interface()
	if err := json.Unmarshal(raw, fresh); err != nil {
		r.t.Fatalf("%s 的 structuredContent 无法解码: %v\n%s", name, err, raw)
	}
	reflect.ValueOf(out).Elem().Set(reflect.ValueOf(fresh).Elem())
	return nil
}

// ok 调用工具并要求成功。
func (r *testRig) ok(name string, args any, out any) {
	r.t.Helper()
	if err := r.call(name, args, out); err != nil {
		r.t.Fatalf("%s 意外失败: %v", name, err)
	}
}

// fails 调用工具并要求返回以 [code] 开头的错误文本。
func (r *testRig) fails(code, name string, args any) string {
	r.t.Helper()
	err := r.call(name, args, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "["+code+"]") {
		r.t.Fatalf("%s 的错误 = %v, want [%s]", name, err, code)
	}
	return err.Error()
}

// createTask 创建一个任务并返回其 task_id。
func (r *testRig) createTask(project, worktree string) string {
	r.t.Helper()
	var created stateView
	r.ok("fsm_create", map[string]any{
		"project": project, "worktree": worktree, "worktree_path": "/repo/" + worktree,
		"metadata": map[string]any{"title": "任务 " + worktree},
	}, &created)
	return created.TaskID
}

// fire 提交一次预期成功的迁移。
func (r *testRig) fire(taskID, event, summary string) transitionView {
	r.t.Helper()
	var got transitionView
	r.ok("fsm_transition", map[string]any{"task_id": taskID, "event": event, "summary": summary}, &got)
	return got
}

// drive 沿主链把任务推进到 target。
func (r *testRig) drive(taskID string, target string) {
	r.t.Helper()
	for _, e := range map[string][]string{
		"DESIGNING":           {"START_DESIGN"},
		"WAIT_SPEC_APPROVAL":  {"START_DESIGN", "SPEC_READY"},
		"CODING":              {"START_DESIGN", "SPEC_READY", "SPEC_APPROVED"},
		"REVIEWING":           {"START_DESIGN", "SPEC_READY", "SPEC_APPROVED", "CODE_SUBMITTED"},
		"WAIT_FINAL_APPROVAL": {"START_DESIGN", "SPEC_READY", "SPEC_APPROVED", "CODE_SUBMITTED", "REVIEW_APPROVED"},
		"DONE":                {"START_DESIGN", "SPEC_READY", "SPEC_APPROVED", "CODE_SUBMITTED", "REVIEW_APPROVED", "FINAL_APPROVED"},
	}[target] {
		r.fire(taskID, e, "推进")
	}
}

func resultText(res *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}
