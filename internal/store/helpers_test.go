package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"state-maestro/internal/fsm"
)

var testCtx = context.Background()

// epoch 是测试时钟的起点。
var epoch = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

// forwardPath 是从 CREATED 到 DONE 的正向迁移路径。
var forwardPath = []struct {
	from fsm.State
	step fsm.Step
	to   fsm.State
}{
	{fsm.StateCreated, fsm.Step{Event: fsm.EventStartDesign}, fsm.StateDesigning},
	{fsm.StateDesigning, fsm.Step{Event: fsm.EventSpecReady}, fsm.StateWaitSpecApproval},
	{fsm.StateWaitSpecApproval, fsm.Step{Event: fsm.EventSpecApproved}, fsm.StateCoding},
	{fsm.StateCoding, fsm.Step{Event: fsm.EventCodeSubmitted}, fsm.StateReviewing},
	{fsm.StateReviewing, fsm.Step{Event: fsm.EventReviewApproved}, fsm.StateWaitFinalApproval},
	{fsm.StateWaitFinalApproval, fsm.Step{Event: fsm.EventFinalApproved}, fsm.StateDone},
}

// testDBPath 返回临时目录下的数据库路径；文件名带空格，顺带验证 SQLite URI 的路径转义。
func testDBPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "state maestro.db")
}

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(testCtx, path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

// newTestStore 打开临时文件数据库，并换上每次取时前进 1 毫秒的时钟，使 updated_at 严格递增。
func newTestStore(t *testing.T) *Store {
	t.Helper()
	s := openTestStore(t, testDBPath(t))
	s.now = tickClock(epoch)
	return s
}

func tickClock(start time.Time) func() time.Time {
	return func() time.Time {
		start = start.Add(time.Millisecond)
		return start
	}
}

func mustCreate(t *testing.T, s *Store, project, worktree string) *Task {
	t.Helper()
	task, err := s.Create(testCtx, CreateInput{
		Project:      project,
		Worktree:     worktree,
		WorktreePath: "/repo/" + worktree,
		Metadata:     map[string]any{"title": "任务 " + worktree},
	})
	if err != nil {
		t.Fatalf("Create(%s, %s): %v", project, worktree, err)
	}
	return task
}

// fireIn 提交一次预期成功的迁移，返回迁移后的快照与新增的轨迹记录。
func fireIn(t *testing.T, s *Store, taskID string, in TransitionInput) (*Task, *Transition) {
	t.Helper()
	task, rec, err := s.Transition(testCtx, taskID, in)
	if err != nil {
		t.Fatalf("Transition %s + %s: %v", taskID, in.Step.Event, err)
	}
	return task, rec
}

// fire 提交一次预期成功的迁移，返回迁移后的快照。
func fire(t *testing.T, s *Store, taskID string, event fsm.Event, summary string) *Task {
	t.Helper()
	task, _ := fireIn(t, s, taskID, TransitionInput{Step: fsm.Step{Event: event, Summary: summary}})
	return task
}

// resume 从 BLOCKED 人工恢复到 target，返回恢复后的快照。
func resume(t *testing.T, s *Store, taskID string, target fsm.State) *Task {
	t.Helper()
	task, _, err := s.Transition(testCtx, taskID, TransitionInput{
		Step: fsm.Step{Event: fsm.EventHumanResume, Summary: "人工已排障", TargetState: target},
	})
	if err != nil {
		t.Fatalf("Transition %s + HUMAN_RESUME -> %s: %v", taskID, target, err)
	}
	return task
}

// drive 沿正向路径把任务推进到 target（target 必须在 CREATED..DONE 的主链上）。
func drive(t *testing.T, s *Store, taskID string, target fsm.State) *Task {
	t.Helper()
	task, err := s.Get(testCtx, taskID)
	if err != nil {
		t.Fatalf("Get(%s): %v", taskID, err)
	}
	for task.State != target {
		var hop *fsm.Step
		for i := range forwardPath {
			if forwardPath[i].from == task.State {
				hop = &forwardPath[i].step
			}
		}
		if hop == nil {
			t.Fatalf("无法从 %s 沿正向路径推进到 %s", task.State, target)
		}
		task = fire(t, s, taskID, hop.Event, "推进")
	}
	return task
}

func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	var e *fsm.Error
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("错误 = %v, want [%s]", err, code)
	}
}

func assertGuards(t *testing.T, got, want fsm.Guards) {
	t.Helper()
	g, w := jsonText(t, got), jsonText(t, want)
	if g != w {
		t.Errorf("guards = %s, want %s", g, w)
	}
}

func countRows(t *testing.T, s *Store, table, taskID string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE task_id = ?`, taskID).Scan(&n); err != nil {
		t.Fatalf("统计 %s 行数: %v", table, err)
	}
	return n
}

// rawInsertTask 绕过 Store 直接插一行任务，用于验证库层约束。
func rawInsertTask(t *testing.T, s *Store, taskID, project, worktree, state string) error {
	t.Helper()
	_, err := s.db.Exec(`INSERT INTO tasks (`+taskColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		taskID, project, worktree, "/repo/"+worktree, state, "{}", "{}", "{}", "2026-12-07T10:00:00.000Z", "2026-12-07T10:00:00.000Z")
	return err
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化 %v 失败: %v", v, err)
	}
	return string(raw)
}

func intPtr(v int) *int       { return &v }
func strPtr(s string) *string { return &s }
func sameIssue(s string) fsm.Step {
	return fsm.Step{Event: fsm.EventCodeFailed, Summary: s, IsSameIssue: true}
}
