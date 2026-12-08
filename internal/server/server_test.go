package server

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"state-maestro/internal/store"
)

const initializeLine = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`

// stdioRun 是 stdio 服务的一种运行方式：RunStdio，或 SDK 未经包装的 Run。
type stdioRun func(ctx context.Context, s *Server) error

func sdkRun(ctx context.Context, s *Server) error {
	return s.mcp.Run(ctx, &mcp.StdioTransport{})
}

// runStdio 把进程的 stdin / stdout 临时换成管道，用 run 启动一次 stdio 服务并返回其结束状态。
// write 向 stdin 写入；cancelAfter 大于 0 时在此时长后取消 ctx（模拟退出信号），此时服务的返回不得依赖 stdin 关闭。
func runStdio(t *testing.T, run stdioRun, write func(w *os.File), cancelAfter time.Duration) error {
	t.Helper()
	st, err := store.Open(testCtx, t.TempDir()+"/stdio.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = r, devNull
	defer func() { os.Stdin, os.Stdout = oldIn, oldOut }()

	ctx, cancel := context.WithCancel(testCtx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, New(st, nil)) }()

	wait := func() error {
		select {
		case err := <-done:
			return err
		case <-time.After(3 * time.Second):
			t.Fatal("stdio 服务未在预期时间内返回")
			return nil
		}
	}
	if write != nil {
		write(w)
	}
	if cancelAfter > 0 {
		time.Sleep(cancelAfter)
		cancel()
		err := wait()
		w.Close()
		return err
	}
	w.Close() // 关闭 stdin 即结束会话
	return wait()
}

// 客户端关闭 stdin、在半行处被强杀、进程收到退出信号，都属于 stdio 服务的正常关闭。
func TestRunStdioEndsCleanly(t *testing.T) {
	tests := []struct {
		name        string
		write       func(w *os.File)
		cancelAfter time.Duration
	}{
		{"请求完整写出后关闭 stdin", func(w *os.File) { w.WriteString(initializeLine + "\n") }, 0},
		{"未收到任何输入就关闭 stdin", func(*os.File) {}, 0},
		{"客户端在半行处被中断", func(w *os.File) { w.WriteString(`{"jsonrpc":"2.0","id":1`) }, 0},
		{"收到退出信号取消 ctx", nil, 200 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := runStdio(t, RunStdio, tt.write, tt.cancelAfter); err != nil {
				t.Errorf("RunStdio 返回错误: %v", err)
			}
		})
	}
}

// 确认 RunStdio 的「正常关闭」判断对应的是 SDK 的真实返回值，而不是想当然的错误类型。
func TestSDKRunRawResults(t *testing.T) {
	if err := runStdio(t, sdkRun, func(w *os.File) { w.WriteString(initializeLine + "\n") }, 0); err != nil {
		t.Errorf("完整输入后关闭 stdin，SDK 原始返回 = %v, want nil", err)
	}
	if err := runStdio(t, sdkRun, func(w *os.File) { w.WriteString(`{"jsonrpc":"2.0","id":1`) }, 0); err != io.ErrUnexpectedEOF {
		t.Errorf("半行后关闭 stdin，SDK 原始返回 = %v, want io.ErrUnexpectedEOF", err)
	}
}
