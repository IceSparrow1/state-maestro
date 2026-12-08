package store

import "state-maestro/internal/fsm"

// 存储层的业务拒绝错误码；与 fsm 领域错误共用 *fsm.Error 类型。
const (
	// CodeTaskNotFound 表示 task_id 不存在。
	CodeTaskNotFound = "TASK_NOT_FOUND"
	// CodeActiveTaskExists 表示同一 (project, worktree) 已有活跃任务。
	CodeActiveTaskExists = "ACTIVE_TASK_EXISTS"
	// CodeBusy 表示数据库被其他进程长时间占用，可重试。
	CodeBusy = "DB_BUSY"
)

// NewError 构造存储层的业务拒绝错误。
func NewError(code, format string, args ...any) error { return fsm.NewError(code, format, args...) }
