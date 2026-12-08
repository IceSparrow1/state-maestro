// Package server 把 Store 暴露为 5 个正交的 MCP 工具，并提供 Streamable HTTP 与 stdio 两种传输。
package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"state-maestro/internal/config"
	"state-maestro/internal/fsm"
	"state-maestro/internal/store"
)

const (
	// Name / Version 是 MCP 握手中报告给客户端的服务标识。
	Name    = "state-maestro"
	Version = "0.1.0"

	instructions = "StateMaestro 是多 Agent 团队（leader + designer / coder / reviewer）的 FSM 状态中枢与进度看板，" +
		"只管理状态与轨迹，不执行 Git、不读写代码、不拉起子 Bot。\n\n" +
		"用法：\n" +
		"1. 用 fsm_create 建任务；同一 project + worktree 同时只能有一个未完结（非 DONE / ABORTED）的任务。\n" +
		"2. 每次推进都调用 fsm_transition 提交事件，返回的 action / next_bot / instruction 告诉 leader 下一步做什么：" +
		"DISPATCH_BOT 表示派发 next_bot；WAIT_USER 表示等待人工（审核 Spec、最终验收或排障）。\n" +
		"3. 任务进入 BLOCKED 后不要自动重试：原因见 guards.block_reason，人工处理后提交 HUMAN_RESUME。\n" +
		"4. summary 与 evidence 只写阶段结果和证据引用（文件路径、文件名、Git ref），不要写入执行日志。" +
		"复盘时用 fsm_get_trajectory 查看轨迹。"
)

// Server 是装配好全部工具的 MCP 服务。
type Server struct {
	mcp   *mcp.Server
	store *store.Store
}

// New 创建 MCP 服务并注册 5 个工具。logger 可为 nil（不记录 SDK 内部日志）。
func New(st *store.Store, logger *slog.Logger) *Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: Name, Version: Version}, &mcp.ServerOptions{
		Instructions: instructions,
		Logger:       logger,
	})
	s := &Server{mcp: srv, store: st}

	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	// 枚举型入参带 enum 约束，Agent 客户端可直接做结构化约束解码；列表字段为空时返回 []，声明为纯 array。
	mcp.AddTool(srv, &mcp.Tool{
		Name: "fsm_create",
		Description: "创建任务（初始状态 CREATED）。同一 (project, worktree) 同时只允许一个未完结（非 DONE / ABORTED）的任务。" +
			"返回创建后的快照及初始 action / next_bot / instruction。",
	}, s.create)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "fsm_get_state",
		Description: "读取任务的当前状态快照：业务锚点、state、guards、evidence、metadata，以及给 leader 的 " +
			"action / next_bot / instruction。不含历史轨迹。",
		Annotations: readOnly,
	}, s.getState)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "fsm_transition",
		Description: "提交事件推进状态机。在单个事务内完成守卫校验、快照更新与轨迹追加；" +
			"非法的 (state, event) 组合会被拒绝且不产生任何副作用。触发熔断时返回 BLOCKED 与 guards.block_reason。",
		InputSchema: inputSchema[transitionArgs](map[string][]any{
			"event":        enumOf(fsm.Events),
			"actor":        enumOf(fsm.Actors),
			"target_state": enumOf(fsm.ResumeTargets),
		}),
	}, s.transition)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "fsm_get_trajectory",
		Description: "分页返回某任务的阶段迁移轨迹（只含状态跃迁级的摘要与证据增量）。" +
			"供 leader 排查跨轮震荡、生成人工验收摘要，或供其他 Agent 观测进度。",
		Annotations:  readOnly,
		InputSchema:  inputSchema[trajectoryArgs](map[string][]any{"order": enumOf(sortOrders)}),
		OutputSchema: outputSchema[trajectoryResult]("items"),
	}, s.getTrajectory)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "fsm_list_tasks",
		Description: "返回精简的任务看板（不含 guards 与 evidence），可按 project / worktree / state 过滤，" +
			"最近更新的在前。",
		Annotations:  readOnly,
		InputSchema:  inputSchema[listArgs](map[string][]any{"state": enumOf(fsm.States)}),
		OutputSchema: outputSchema[listResult]("tasks"),
	}, s.listTasks)
	return s
}

// RunHTTP 以 Streamable HTTP 启动服务并阻塞，直到 ctx 被取消或监听出错。
func RunHTTP(ctx context.Context, s *Server, cfg *config.Config, logger *slog.Logger) error {
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           s.HTTPHandler(cfg.MCPPath, cfg.AuthToken),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()

	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logger.Info("正在关闭 HTTP 服务")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// RunStdio 以 stdio 传输运行服务并阻塞，直到 stdin 关闭或 ctx 被取消。协议数据走 stdout，日志必须走 stderr。
func RunStdio(ctx context.Context, s *Server) error {
	err := s.mcp.Run(ctx, &mcp.StdioTransport{})
	switch {
	case err == nil:
		return nil // 客户端正常关闭 stdin
	case errors.Is(err, io.ErrUnexpectedEOF):
		return nil // 客户端在半行处被中断（如被强杀），不是服务端错误
	case ctx.Err() != nil:
		return nil // 退出信号取消了 ctx：由此引起的结束属于正常关闭
	}
	return err
}
