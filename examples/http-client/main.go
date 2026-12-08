// Command http-client 演示外部 Agent 如何经 Streamable HTTP（带 Bearer Token）接入 StateMaestro。
//
//	go run ./examples/http-client -url http://127.0.0.1:8765/mcp -token <TOKEN>
//
// 每次运行都会创建一个新的演示任务；不想污染常用数据库，可给服务指定 -db。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	url := flag.String("url", "http://127.0.0.1:8765/mcp", "StateMaestro 的 MCP 端点")
	token := flag.String("token", os.Getenv("STATE_MAESTRO_AUTH_TOKEN"), "Bearer Token（默认取 STATE_MAESTRO_AUTH_TOKEN）")
	flag.Parse()
	if err := run(*url, *token); err != nil {
		fmt.Fprintln(os.Stderr, "http-client:", err)
		os.Exit(1)
	}
}

func run(url, token string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "leader", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   url,
		HTTPClient: &http.Client{Transport: bearerTransport{token: token}},
	}, nil)
	if err != nil {
		return fmt.Errorf("连接失败（网络或鉴权）: %w", err)
	}
	defer session.Close()

	// 1. 创建任务。
	worktree := fmt.Sprintf("feature/demo-%d", time.Now().UnixNano())
	created, err := call(ctx, session, "fsm_create", map[string]any{
		"project": "shop", "worktree": worktree, "worktree_path": "/repo/" + worktree,
		"metadata": map[string]any{"title": "演示任务"},
	})
	if err != nil {
		return err
	}
	taskID, _ := created["task_id"].(string)
	fmt.Printf("created : %s  state=%s  action=%s  next_bot=%v\n", taskID, created["state"], created["action"], created["next_bot"])

	// 2. 提交事件推进状态机，并增量补充证据。
	moved, err := call(ctx, session, "fsm_transition", map[string]any{
		"task_id": taskID, "event": "START_DESIGN", "summary": "开始设计",
		"evidence_patch": map[string]any{"spec_files": []any{"docs/spec.md"}},
	})
	if err != nil {
		return err
	}
	fmt.Printf("moved   : %s -> %s  seq=%v\n", moved["from_state"], moved["state"], moved["seq"])

	// 3. 非法迁移以工具错误返回，文本以 [CODE] 开头；状态不变。
	_, err = call(ctx, session, "fsm_transition", map[string]any{
		"task_id": taskID, "event": "CODE_SUBMITTED", "summary": "还没写代码",
	})
	fmt.Printf("rejected: %v\n", err)

	// 4. 读取轻量快照。
	state, err := call(ctx, session, "fsm_get_state", map[string]any{"project": "shop", "worktree": worktree})
	if err != nil {
		return err
	}
	fmt.Printf("state   : %s  evidence=%v\n", state["state"], state["evidence"])
	return nil
}

// call 调用工具并返回结构化内容；工具返回 isError 时，返回值是其中的错误文本。
func call(ctx context.Context, session *mcp.ClientSession, name string, args map[string]any) (map[string]any, error) {
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, fmt.Errorf("%s 协议层失败: %w", name, err)
	}
	if res.IsError {
		var text string
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				text += tc.Text
			}
		}
		return nil, errors.New(text)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(raw, &out)
}

// bearerTransport 给每个请求加上 Authorization: Bearer <token>。
type bearerTransport struct {
	token string
}

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(clone)
}
