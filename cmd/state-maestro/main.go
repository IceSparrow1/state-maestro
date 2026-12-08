// Command state-maestro 是多 Agent 协作团队（leader + designer / coder / reviewer）的 FSM 状态编排 MCP Server。
//
// 它只负责状态机与轨迹管理：不执行 Git 命令、不读写业务代码库、不拉起子 Bot。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"state-maestro/internal/config"
	"state-maestro/internal/server"
	"state-maestro/internal/store"
)

func main() {
	if err := run(os.Args[1:], os.Getenv, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "state-maestro:", err)
		os.Exit(1)
	}
}

// run 加载配置、打开数据库，并按传输协议运行，直到收到退出信号或 stdin 关闭。
// errOut 接收日志与报错；stdio 模式下它必须是 stderr，因为 stdout 是协议通道。
func run(args []string, getenv func(string) string, errOut io.Writer) error {
	cfg, err := config.Load(args, getenv, errOut)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil // 用法已输出
		}
		return err
	}
	logger := newLogger(errOut, cfg.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	srv := server.New(st, newSDKLogger(errOut, cfg.LogLevel))
	switch cfg.Transport {
	case config.TransportStdio:
		logger.Info("state-maestro 启动", "transport", "stdio", "db", cfg.DBPath)
		return server.RunStdio(ctx, srv)
	default:
		if cfg.AuthToken == "" {
			logger.Warn("HTTP 模式未启用鉴权：能访问该端口的客户端都可读写全部任务；" +
				"如需鉴权请设置 " + config.EnvAuthToken + " 或 -token")
		}
		logger.Info("state-maestro 启动", "transport", "http", "addr", cfg.Addr,
			"mcp_path", cfg.MCPPath, "db", cfg.DBPath, "auth", cfg.AuthToken != "")
		return server.RunHTTP(ctx, srv, cfg, logger)
	}
}

// newLogger 创建写往 out 的文本日志器；级别非法时退回 info。
func newLogger(out io.Writer, level string) *slog.Logger {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: lv}))
}

// newSDKLogger 是交给 MCP SDK 的日志器。SDK 在 info 级会为每个请求记录数行会话生命周期日志
// （无状态模式下每个请求都是一次临时会话），过于嘈杂，因此平时只保留 warn 以上，log-level=debug 时才全部放开。
func newSDKLogger(out io.Writer, level string) *slog.Logger {
	lv := slog.LevelWarn
	if level == "debug" {
		lv = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: lv}))
}
