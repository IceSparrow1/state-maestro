// Command stdio-client 演示 MCP 客户端如何以 stdio 方式拉起并连接 StateMaestro（本地调试用）。
//
//	go run ./examples/stdio-client -server /absolute/path/state-maestro
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	server := flag.String("server", "", "state-maestro 可执行文件的绝对路径")
	db := flag.String("db", "", "传给服务的 -db；留空则用服务的默认数据库路径")
	flag.Parse()
	if *server == "" {
		fmt.Fprintln(os.Stderr, "用法: stdio-client -server /absolute/path/state-maestro [-db <path>]")
		os.Exit(2)
	}

	args := []string{"-transport", "stdio"}
	if *db != "" {
		args = append(args, "-db", *db)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "leader", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: exec.Command(*server, args...)}, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stdio-client:", err)
		os.Exit(1)
	}

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stdio-client:", err)
		os.Exit(1)
	}
	names := make([]string, len(tools.Tools))
	for i, t := range tools.Tools {
		names[i] = t.Name
	}
	fmt.Println("tools:", names)

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fsm_list_tasks",
		Arguments: map[string]any{"limit": 5},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "stdio-client:", err)
		os.Exit(1)
	}
	fmt.Println("tasks:", string(mustJSON(res.StructuredContent)))

	// Close 会关闭服务的 stdin；服务随后正常退出。
	if err := session.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "stdio-client:", err)
		os.Exit(1)
	}
}

func mustJSON(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}
