package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"state-maestro/internal/fsm"
)

// Task 是任务的当前快照：业务锚点层 + FSM 核心层 + Agent 扩展层。
type Task struct {
	// 业务锚点层，创建后不可变。
	TaskID       string
	Project      string
	Worktree     string
	WorktreePath string

	// FSM 核心层，只能经 Transition 改写。
	State  fsm.State
	Guards fsm.Guards

	// Agent 扩展层，经 patch 增量合并。
	Evidence map[string]any
	Metadata map[string]any

	CreatedAt string
	UpdatedAt string
}

// CreateInput 是创建任务的输入。
type CreateInput struct {
	Project      string
	Worktree     string
	WorktreePath string
	// TaskID 为空时由服务端生成。
	TaskID string
	// MaxCodeRetries / MaxReviewBounces 为 nil 时取 fsm 的默认值。
	MaxCodeRetries   *int
	MaxReviewBounces *int
	Evidence         map[string]any
	Metadata         map[string]any
}

// maxTaskIDRunes 是调用方自定义 task_id 的长度上限。
const maxTaskIDRunes = 128

// 分页上限。
const (
	// MaxTrajectoryLimit 是单次轨迹查询的最大条数。
	MaxTrajectoryLimit = 200
	// MaxListLimit 是单次看板查询的最大条数。
	MaxListLimit = 500
)

// scanner 是 *sql.Row 与 *sql.Rows 共有的 Scan 方法。
type scanner interface{ Scan(dest ...any) error }

const (
	taskColumns = `task_id, project, worktree, worktree_path, state, guards, evidence, metadata, created_at, updated_at`
	selectTask  = `SELECT ` + taskColumns + ` FROM tasks WHERE task_id = ?`
)

// Create 创建一个处于 CREATED 状态的任务。
// 同一 (project, worktree) 已有非终态任务、或 task_id 已被占用时返回业务错误，不写入任何数据。
func (s *Store) Create(ctx context.Context, in CreateInput) (*Task, error) {
	project, err := requiredAnchor("project", in.Project)
	if err != nil {
		return nil, err
	}
	worktree, err := requiredAnchor("worktree", in.Worktree)
	if err != nil {
		return nil, err
	}
	worktreePath, err := requiredAnchor("worktree_path", in.WorktreePath)
	if err != nil {
		return nil, err
	}

	taskID := strings.TrimSpace(in.TaskID)
	if taskID == "" {
		taskID = newTaskID()
	} else if utf8.RuneCountInString(taskID) > maxTaskIDRunes {
		return nil, NewError(fsm.CodeInvalidArgument, "task_id 不能超过 %d 个字符", maxTaskIDRunes)
	}
	maxCodeRetries, err := threshold("max_code_retries", in.MaxCodeRetries, fsm.DefaultMaxCodeRetries)
	if err != nil {
		return nil, err
	}
	maxReviewBounces, err := threshold("max_review_bounces", in.MaxReviewBounces, fsm.DefaultMaxReviewBounces)
	if err != nil {
		return nil, err
	}
	// 返回的快照从即将落库的 JSON 解码，保证与随后 Get 读出的内容逐字节一致。
	evidenceJSON, err := normalizeObject("evidence", in.Evidence)
	if err != nil {
		return nil, err
	}
	metadataJSON, err := normalizeObject("metadata", in.Metadata)
	if err != nil {
		return nil, err
	}
	evidence, err := decodeObject(evidenceJSON)
	if err != nil {
		return nil, err
	}
	metadata, err := decodeObject(metadataJSON)
	if err != nil {
		return nil, err
	}
	guards := fsm.NewGuards(maxCodeRetries, maxReviewBounces)
	guardsJSON, err := json.Marshal(guards)
	if err != nil {
		return nil, fmt.Errorf("序列化 guards 失败: %w", err)
	}

	now := s.timestamp()
	t := &Task{
		TaskID:       taskID,
		Project:      project,
		Worktree:     worktree,
		WorktreePath: worktreePath,
		State:        fsm.StateCreated,
		Guards:       guards,
		Evidence:     evidence,
		Metadata:     metadata,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, dbError("开启创建事务", err)
	}
	defer tx.Rollback()

	if err := rejectActiveConflict(ctx, tx, t); err != nil {
		return nil, err
	}
	var dup int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE task_id = ?`, taskID).Scan(&dup)
	if err != nil {
		return nil, dbError("查询 task_id", err)
	}
	if dup > 0 {
		return nil, NewError(fsm.CodeInvalidArgument, "task_id %q 已存在", taskID)
	}

	// BEGIN IMMEDIATE 自事务开始即持有写锁：上面的两项预检与这里的写入之间不可能有其他写入者介入。
	// 「每个 worktree 只有一个活跃任务」另由 idx_tasks_active 在库层兜底。
	if _, err := tx.ExecContext(ctx, `INSERT INTO tasks (`+taskColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		taskID, project, worktree, worktreePath, t.State, string(guardsJSON), evidenceJSON, metadataJSON, now, now); err != nil {
		return nil, dbError("写入任务", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, dbError("提交创建事务", err)
	}
	return t, nil
}

// Get 按 task_id 读取任务快照。
func (s *Store) Get(ctx context.Context, taskID string) (*Task, error) {
	return scanTask(s.db.QueryRowContext(ctx, selectTask, taskID), taskID)
}

// GetByWorktree 读取 (project, worktree) 下的任务快照：优先返回活跃任务，否则返回最近更新的终态任务。
func (s *Store) GetByWorktree(ctx context.Context, project, worktree string) (*Task, error) {
	// (state IN ('DONE', 'ABORTED')) 对活跃任务为 0、终态任务为 1，活跃任务因此整体排在前面；
	// rowid 是插入顺序，作为时间戳相同时的兜底，保证结果确定。
	const q = `SELECT ` + taskColumns + ` FROM tasks
	 WHERE project = ? AND worktree = ?
	 ORDER BY (state IN ('DONE', 'ABORTED')), updated_at DESC, created_at DESC, rowid DESC
	 LIMIT 1`
	key := project + " @ " + worktree
	return scanTask(s.db.QueryRowContext(ctx, q, project, worktree), key)
}

// rejectActiveConflict 在事务内检查同一 (project, worktree) 是否已有非终态任务。
func rejectActiveConflict(ctx context.Context, tx *sql.Tx, t *Task) error {
	const q = `SELECT task_id, state FROM tasks
	 WHERE project = ? AND worktree = ? AND state NOT IN ('DONE', 'ABORTED')`
	var activeID, activeState string
	err := tx.QueryRowContext(ctx, q, t.Project, t.Worktree).Scan(&activeID, &activeState)
	switch {
	case err == nil:
		return NewError(CodeActiveTaskExists,
			"(project=%s, worktree=%s) 已有活跃任务 %s（状态 %s）；同一 worktree 同时只允许一个非终态任务，需先将其推进到 DONE / ABORTED",
			t.Project, t.Worktree, activeID, activeState)
	case errors.Is(err, sql.ErrNoRows):
		return nil
	default:
		return dbError("查询活跃任务", err)
	}
}

// scanTask 把一行任务记录解码为快照；行不存在时返回 TASK_NOT_FOUND。
func scanTask(row scanner, key string) (*Task, error) {
	var guardsRaw, evidenceRaw, metadataRaw string
	t := &Task{}
	err := row.Scan(&t.TaskID, &t.Project, &t.Worktree, &t.WorktreePath, &t.State,
		&guardsRaw, &evidenceRaw, &metadataRaw, &t.CreatedAt, &t.UpdatedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, NewError(CodeTaskNotFound, "任务不存在: %s", key)
	case err != nil:
		return nil, fmt.Errorf("读取任务快照失败: %w", err)
	}
	if err := json.Unmarshal([]byte(guardsRaw), &t.Guards); err != nil {
		return nil, fmt.Errorf("解码任务 %s 的 guards 失败: %w", t.TaskID, err)
	}
	if t.Evidence, err = decodeObject(evidenceRaw); err != nil {
		return nil, fmt.Errorf("解码任务 %s 的 evidence 失败: %w", t.TaskID, err)
	}
	if t.Metadata, err = decodeObject(metadataRaw); err != nil {
		return nil, fmt.Errorf("解码任务 %s 的 metadata 失败: %w", t.TaskID, err)
	}
	return t, nil
}

// Filter 是看板查询条件；零值字段表示不过滤。
type Filter struct {
	Project    string
	Worktree   string
	State      fsm.State
	ActiveOnly bool
	// Limit 是返回条数上限，范围 [1, MaxListLimit]。
	Limit int
}

// TaskBrief 是看板列表里的精简任务。
type TaskBrief struct {
	TaskID       string
	Project      string
	Worktree     string
	WorktreePath string
	State        fsm.State
	UpdatedAt    string
	// Metadata 是 metadata 的摘要，仅保留顶层标量。
	Metadata map[string]any
}

// List 按最近更新优先返回任务看板。
func (s *Store) List(ctx context.Context, f Filter) ([]TaskBrief, error) {
	if f.Limit < 1 || f.Limit > MaxListLimit {
		return nil, NewError(fsm.CodeInvalidArgument, "limit 必须在 1 到 %d 之间（收到 %d）", MaxListLimit, f.Limit)
	}
	if f.State != "" && !fsm.ValidState(f.State) {
		return nil, NewError(fsm.CodeInvalidArgument, "state 必须是已定义的状态（收到 %q）", f.State)
	}

	conds, args := []string{}, []any{}
	if v := strings.TrimSpace(f.Project); v != "" {
		conds, args = append(conds, "project = ?"), append(args, v)
	}
	if v := strings.TrimSpace(f.Worktree); v != "" {
		conds, args = append(conds, "worktree = ?"), append(args, v)
	}
	if f.State != "" {
		conds, args = append(conds, "state = ?"), append(args, f.State)
	}
	if f.ActiveOnly {
		conds = append(conds, "state NOT IN ('DONE', 'ABORTED')")
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	const cols = `task_id, project, worktree, worktree_path, state, updated_at, metadata`
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+cols+` FROM tasks`+where+` ORDER BY updated_at DESC, task_id LIMIT ?`,
		append(args, f.Limit)...)
	if err != nil {
		return nil, dbError("查询任务看板", err)
	}
	defer rows.Close()

	out := []TaskBrief{}
	for rows.Next() {
		var b TaskBrief
		var metadataRaw string
		if err := rows.Scan(&b.TaskID, &b.Project, &b.Worktree, &b.WorktreePath, &b.State, &b.UpdatedAt, &metadataRaw); err != nil {
			return nil, fmt.Errorf("读取任务看板行失败: %w", err)
		}
		metadata, err := decodeObject(metadataRaw)
		if err != nil {
			return nil, fmt.Errorf("解码任务 %s 的 metadata 失败: %w", b.TaskID, err)
		}
		b.Metadata = summarizeMetadata(metadata)
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, dbError("遍历任务看板", err)
	}
	return out, nil
}

// requiredAnchor 校验并规范化一个必填的业务锚点。
func requiredAnchor(name, value string) (string, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return "", NewError(fsm.CodeInvalidArgument, "%s 不能为空", name)
	}
	return v, nil
}

// threshold 解析可选的守卫阈值：nil 取默认值，负数非法。
func threshold(name string, value *int, def int) (int, error) {
	if value == nil {
		return def, nil
	}
	if *value < 0 {
		return 0, NewError(fsm.CodeInvalidArgument, "%s 不能为负数（收到 %d）", name, *value)
	}
	return *value, nil
}

// newTaskID 生成短任务号：前缀 t- 加 12 位 base32 随机字符（60 bit 熵），便于 Agent 读写。
func newTaskID() string {
	return "t-" + strings.ToLower(rand.Text()[:12])
}
