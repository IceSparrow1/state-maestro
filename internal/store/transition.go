package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"state-maestro/internal/fsm"
)

// TransitionInput 是一次迁移尝试的完整输入。
type TransitionInput struct {
	Step fsm.Step
	// Actor 为空时默认 leader。
	Actor         fsm.Actor
	EvidencePatch map[string]any
	MetadataPatch map[string]any
}

// Transition 是 transitions 表中的一条轨迹记录。
type Transition struct {
	TaskID    string
	Seq       int
	FromState fsm.State
	Event     fsm.Event
	ToState   fsm.State
	Actor     fsm.Actor
	Summary   string
	// EvidenceDelta 是本次提交的 evidence 增量；未提交时为 nil。
	EvidenceDelta map[string]any
	CreatedAt     string
}

// Transition 在单个事务内执行一次迁移，返回迁移后的快照与新增的轨迹记录：
//
//	BEGIN IMMEDIATE → 读取快照 → fsm.Apply 守卫计算 → UPDATE tasks → INSERT transitions → COMMIT
//
// 任何一步失败都会整体回滚：状态不变，也不写脏轨迹。
func (s *Store) Transition(ctx context.Context, taskID string, in TransitionInput) (*Task, *Transition, error) {
	actor := in.Actor
	if actor == "" {
		actor = fsm.ActorLeader
	}
	if !fsm.ValidActor(actor) {
		return nil, nil, NewError(fsm.CodeInvalidArgument,
			"actor 必须是 leader / designer / coder / reviewer / user 之一（收到 %q）", actor)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, dbError("开启迁移事务", err)
	}
	defer tx.Rollback()

	cur, err := scanTask(tx.QueryRowContext(ctx, selectTask, taskID), taskID)
	if err != nil {
		return nil, nil, err
	}
	res, err := fsm.Apply(cur.State, cur.Guards, in.Step)
	if err != nil {
		return nil, nil, err
	}
	evidenceJSON, err := mergePatch("evidence", cur.Evidence, in.EvidencePatch)
	if err != nil {
		return nil, nil, err
	}
	metadataJSON, err := mergePatch("metadata", cur.Metadata, in.MetadataPatch)
	if err != nil {
		return nil, nil, err
	}
	// 返回的快照取自即将落库的 JSON，保证与随后 Get 读出的内容逐字节一致；
	// 在写入之前解码，使「返回错误 ⇔ 什么都没提交」无条件成立。
	evidence, err := decodeObject(evidenceJSON)
	if err != nil {
		return nil, nil, err
	}
	metadata, err := decodeObject(metadataJSON)
	if err != nil {
		return nil, nil, err
	}
	guardsJSON, err := json.Marshal(res.Guards)
	if err != nil {
		return nil, nil, fmt.Errorf("序列化 guards 失败: %w", err)
	}

	// evidence_delta 记录本次提交的增量原文（含表示删除的 null）；未提交时存 SQL NULL。
	var evidenceDelta any
	var evidenceDeltaMap map[string]any
	if in.EvidencePatch != nil {
		var delta string
		if delta, err = marshalChecked("evidence_patch", in.EvidencePatch); err != nil {
			return nil, nil, err
		}
		evidenceDelta = delta
		if evidenceDeltaMap, err = decodeObject(delta); err != nil {
			return nil, nil, err
		}
	}

	now := s.timestamp()
	var seq int
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM transitions WHERE task_id = ?`, taskID).Scan(&seq)
	if err != nil {
		return nil, nil, dbError("分配轨迹序号", err)
	}

	// BEGIN IMMEDIATE 保证了读-算-写的独占：快照不可能在事务期间被改写，无需乐观锁。
	if _, err := tx.ExecContext(ctx, `UPDATE tasks
	 SET state = ?, guards = ?, evidence = ?, metadata = ?, updated_at = ?
	 WHERE task_id = ?`,
		res.To, string(guardsJSON), evidenceJSON, metadataJSON, now, taskID); err != nil {
		return nil, nil, dbError("更新任务快照", err)
	}

	rec := &Transition{
		TaskID:        taskID,
		Seq:           seq,
		FromState:     cur.State,
		Event:         in.Step.Event,
		ToState:       res.To,
		Actor:         actor,
		Summary:       res.Summary,
		EvidenceDelta: evidenceDeltaMap,
		CreatedAt:     now,
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO transitions
	 (task_id, seq, from_state, event, to_state, actor, summary, evidence_delta, created_at)
	 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		taskID, seq, cur.State, in.Step.Event, res.To, actor, res.Summary, evidenceDelta, now)
	if err != nil {
		return nil, nil, dbError("追加迁移轨迹", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, dbError("提交迁移事务", err)
	}

	cur.State, cur.Guards = res.To, res.Guards
	cur.Evidence, cur.Metadata = evidence, metadata
	cur.UpdatedAt = now
	return cur, rec, nil
}

// Page 是轨迹分页参数。
type Page struct {
	// Limit 是返回条数上限，范围 [1, MaxTrajectoryLimit]。
	Limit int
	// Offset 是偏移量，作用于排序后的结果集。
	Offset int
	// Desc 为 true 时按 seq 降序（最新在前）。
	Desc bool
}

// Trajectory 是一页轨迹及其总数。
type Trajectory struct {
	Items []Transition
	Total int
}

// Trajectory 分页返回某任务的迁移轨迹；任务不存在时返回 TASK_NOT_FOUND。
func (s *Store) Trajectory(ctx context.Context, taskID string, p Page) (*Trajectory, error) {
	if p.Limit < 1 || p.Limit > MaxTrajectoryLimit {
		return nil, NewError(fsm.CodeInvalidArgument, "limit 必须在 1 到 %d 之间（收到 %d）", MaxTrajectoryLimit, p.Limit)
	}
	if p.Offset < 0 {
		return nil, NewError(fsm.CodeInvalidArgument, "offset 不能为负数（收到 %d）", p.Offset)
	}

	// 只读事务保证 total 与 items 来自同一份数据。
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, dbError("开启查询事务", err)
	}
	defer tx.Rollback()

	var exists int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM tasks WHERE task_id = ?`, taskID).Scan(&exists)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, NewError(CodeTaskNotFound, "任务不存在: task_id=%s", taskID)
	case err != nil:
		return nil, dbError("查询任务", err)
	}

	out := &Trajectory{Items: []Transition{}}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM transitions WHERE task_id = ?`, taskID).Scan(&out.Total); err != nil {
		return nil, dbError("统计轨迹", err)
	}

	order := "ASC"
	if p.Desc {
		order = "DESC"
	}
	rows, err := tx.QueryContext(ctx, `SELECT task_id, seq, from_state, event, to_state, actor, summary, evidence_delta, created_at
	 FROM transitions WHERE task_id = ? ORDER BY seq `+order+` LIMIT ? OFFSET ?`, taskID, p.Limit, p.Offset)
	if err != nil {
		return nil, dbError("查询迁移轨迹", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r Transition
		var delta sql.NullString
		if err := rows.Scan(&r.TaskID, &r.Seq, &r.FromState, &r.Event, &r.ToState, &r.Actor, &r.Summary, &delta, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("读取迁移轨迹行失败: %w", err)
		}
		if delta.Valid {
			if r.EvidenceDelta, err = decodeObject(delta.String); err != nil {
				return nil, fmt.Errorf("解码任务 %s 第 %d 条轨迹的 evidence_delta 失败: %w", taskID, r.Seq, err)
			}
		}
		out.Items = append(out.Items, r)
	}
	if err := rows.Err(); err != nil {
		return nil, dbError("遍历迁移轨迹", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, dbError("提交查询事务", err)
	}
	return out, nil
}
