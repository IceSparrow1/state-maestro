// Package store 是 StateMaestro 的持久层：单文件 SQLite（WAL）上的任务快照与 append-only 迁移轨迹。
//
// 写入一律在 BEGIN IMMEDIATE 事务内完成：快照更新与轨迹追加要么同时生效，要么都不生效。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	// 纯 Go 实现的 SQLite 驱动，无 CGO 依赖。
	sqlite3 "modernc.org/sqlite"
)

// sqliteBusy 是 SQLITE_BUSY 的主错误码。驱动返回的是扩展错误码，比较前需掩去扩展位（低 8 位才是主码）。
const sqliteBusy = 5

// timestampLayout 是 ISO-8601 UTC 时间戳，固定毫秒精度，保证字符串序与时间序一致。
const timestampLayout = "2006-01-02T15:04:05.000Z07:00"

// Store 封装一个 SQLite 数据库句柄；所有方法都可并发调用。
type Store struct {
	db  *sql.DB
	now func() time.Time // 取当前时间，测试可替换
}

// Open 打开（必要时创建）path 上的数据库并完成幂等迁移。
func Open(ctx context.Context, path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("解析数据库路径失败: %w", err)
	}
	if dir := filepath.Dir(abs); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("创建数据库目录失败: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dsn(abs))
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	// 单连接：进程内的读写经连接池天然串行化；跨进程由 BEGIN IMMEDIATE + busy_timeout 协调。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &Store{db: db, now: func() time.Time { return time.Now().UTC() }}
	if err := s.init(ctx, abs); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) init(ctx context.Context, path string) error {
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("连接数据库失败: %w", err)
	}
	var mode string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return fmt.Errorf("读取 journal_mode 失败: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("无法在 %s 上启用 WAL 模式（journal_mode=%s）", path, mode)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return dbError("开启迁移事务", err)
	}
	defer tx.Rollback()
	for _, stmt := range schema {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("执行建表语句失败: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return dbError("提交迁移事务", err)
	}
	return nil
}

// Close 关闭数据库连接。
func (s *Store) Close() error { return s.db.Close() }

// SetClock 替换取当前时间的函数（始终按 UTC 使用），供需要确定性时间戳的调用方或测试使用。
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// Ping 检查数据库是否可访问。
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// dsn 拼接 SQLite URI：写事务以 BEGIN IMMEDIATE 开启，其余参数为每个连接生效的 PRAGMA。
func dsn(path string) string {
	q := url.Values{}
	q.Set("_txlock", "immediate")
	for _, pragma := range []string{"busy_timeout(5000)", "foreign_keys(ON)", "journal_mode(WAL)", "synchronous(NORMAL)"} {
		q.Add("_pragma", pragma)
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}
	return u.String()
}

// schema 是幂等的建表语句。终态集合出现在 idx_tasks_active 的 WHERE 里，终态变更时需同步修改。
var schema = []string{
	`CREATE TABLE IF NOT EXISTS tasks (
		task_id       TEXT PRIMARY KEY,
		project       TEXT NOT NULL,
		worktree      TEXT NOT NULL,
		worktree_path TEXT NOT NULL,
		state         TEXT NOT NULL,
		guards        TEXT NOT NULL,
		evidence      TEXT NOT NULL DEFAULT '{}',
		metadata      TEXT NOT NULL DEFAULT '{}',
		created_at    TEXT NOT NULL,
		updated_at    TEXT NOT NULL
	)`,
	// 同一 (project, worktree) 同时只允许一个非终态任务；终态后允许重新创建。
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_active
	 ON tasks (project, worktree) WHERE state NOT IN ('DONE', 'ABORTED')`,
	`CREATE TABLE IF NOT EXISTS transitions (
		id             INTEGER PRIMARY KEY AUTOINCREMENT,
		task_id        TEXT NOT NULL REFERENCES tasks (task_id),
		seq            INTEGER NOT NULL,
		from_state     TEXT NOT NULL,
		event          TEXT NOT NULL,
		to_state       TEXT NOT NULL,
		actor          TEXT NOT NULL,
		summary        TEXT NOT NULL,
		evidence_delta TEXT,
		created_at     TEXT NOT NULL,
		UNIQUE (task_id, seq)
	)`,
}

// dbError 把 SQLite 的「数据库忙」翻译成可重试的业务提示，其余错误原样包装返回。
func dbError(op string, err error) error {
	var sqliteErr *sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqliteBusy {
		return NewError(CodeBusy, "数据库被其他进程占用，%s失败，请稍后重试", op)
	}
	return fmt.Errorf("%s失败: %w", op, err)
}

func (s *Store) timestamp() string { return s.now().UTC().Format(timestampLayout) }
