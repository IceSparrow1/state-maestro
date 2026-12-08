package store

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"state-maestro/internal/fsm"
)

var taskIDPattern = regexp.MustCompile(`^t-[a-z2-7]{12}$`)

func TestCreate(t *testing.T) {
	s := newTestStore(t)
	task, err := s.Create(testCtx, CreateInput{
		Project:      " shop ",
		Worktree:     " feature/login ",
		WorktreePath: " /repo/feature-login ",
		Evidence:     map[string]any{"spec_files": []any{"docs/spec.md"}},
		Metadata:     map[string]any{"title": "登录改造", "priority": "P0"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// 业务锚点：去首尾空白后原样保存。
	if task.Project != "shop" || task.Worktree != "feature/login" || task.WorktreePath != "/repo/feature-login" {
		t.Errorf("业务锚点 = (%q, %q, %q)", task.Project, task.Worktree, task.WorktreePath)
	}
	if task.State != fsm.StateCreated {
		t.Errorf("state = %s, want CREATED", task.State)
	}
	assertGuards(t, task.Guards, fsm.NewGuards(3, 3))
	if got := jsonText(t, task.Evidence); got != `{"spec_files":["docs/spec.md"]}` {
		t.Errorf("evidence = %s", got)
	}
	if got := jsonText(t, task.Metadata); got != `{"priority":"P0","title":"登录改造"}` {
		t.Errorf("metadata = %s", got)
	}

	// 时间戳：ISO-8601 UTC，创建时 created_at == updated_at。
	if task.CreatedAt != task.UpdatedAt {
		t.Errorf("created_at = %s, updated_at = %s", task.CreatedAt, task.UpdatedAt)
	}
	if task.CreatedAt != "2026-12-07T10:00:00.001Z" {
		t.Errorf("created_at = %s", task.CreatedAt)
	}
	if ts, err := time.Parse(timestampLayout, task.CreatedAt); err != nil || ts.Location() != time.UTC {
		t.Errorf("created_at 不是可解析的 UTC 时间: (%v, %v)", ts, err)
	}
	if !taskIDPattern.MatchString(task.TaskID) {
		t.Errorf("task_id = %q, 不符合 t-xxxxxxxxxxxx", task.TaskID)
	}

	// 返回的快照与落库后读出的完全一致。
	got, err := s.Get(testCtx, task.TaskID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !reflect.DeepEqual(got, task) {
		t.Errorf("Get = %+v, want %+v", got, task)
	}
}

func TestNewTaskIDUnique(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := newTaskID()
		if !taskIDPattern.MatchString(id) {
			t.Fatalf("task_id = %q, 不符合 t-xxxxxxxxxxxx", id)
		}
		if seen[id] {
			t.Fatalf("task_id 重复: %s", id)
		}
		seen[id] = true
	}
}

func TestCreateCustomValues(t *testing.T) {
	s := newTestStore(t)
	task, err := s.Create(testCtx, CreateInput{
		TaskID:           "  LOGIN-1  ",
		Project:          "shop",
		Worktree:         "wt",
		WorktreePath:     "/repo/wt",
		MaxCodeRetries:   intPtr(1),
		MaxReviewBounces: intPtr(0),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if task.TaskID != "LOGIN-1" {
		t.Errorf("task_id = %q, want LOGIN-1", task.TaskID)
	}
	assertGuards(t, task.Guards, fsm.Guards{MaxCodeRetries: 1, MaxReviewBounces: 0})
	// 未提供 evidence / metadata 时是空对象，而不是 null。
	if task.Evidence == nil || len(task.Evidence) != 0 || task.Metadata == nil || len(task.Metadata) != 0 {
		t.Errorf("evidence = %v, metadata = %v, want 空对象", task.Evidence, task.Metadata)
	}
}

func TestCreateValidation(t *testing.T) {
	s := newTestStore(t)
	big := strings.Repeat("x", maxObjectBytes+1)
	base := CreateInput{Project: "shop", Worktree: "wt", WorktreePath: "/repo/wt"}

	tests := []struct {
		name    string
		patch   func(*CreateInput)
		wantSub string
	}{
		{"project 为空", func(in *CreateInput) { in.Project = " " }, "project"},
		{"worktree 为空白", func(in *CreateInput) { in.Worktree = "  " }, "worktree"},
		{"worktree_path 为空", func(in *CreateInput) { in.WorktreePath = "" }, "worktree_path"},
		{"max_code_retries 为负", func(in *CreateInput) { in.MaxCodeRetries = intPtr(-1) }, "max_code_retries"},
		{"max_review_bounces 为负", func(in *CreateInput) { in.MaxReviewBounces = intPtr(-1) }, "max_review_bounces"},
		{"task_id 过长", func(in *CreateInput) { in.TaskID = strings.Repeat("长", maxTaskIDRunes+1) }, "task_id"},
		{"evidence 过大", func(in *CreateInput) { in.Evidence = map[string]any{"log": big} }, "evidence"},
		{"metadata 过大", func(in *CreateInput) { in.Metadata = map[string]any{"log": big} }, "metadata"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := base
			tt.patch(&in)
			_, err := s.Create(testCtx, in)
			assertCode(t, err, fsm.CodeInvalidArgument)
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("错误 %q 不包含 %q", err, tt.wantSub)
			}
		})
	}
	if n := countRows(t, s, "tasks", ""); n != 0 {
		t.Errorf("校验失败仍写入了 %d 行", n)
	}
}

func TestCreateActiveTaskUniqueness(t *testing.T) {
	s := newTestStore(t)
	first := mustCreate(t, s, "shop", "feature/login")
	same := CreateInput{Project: "shop", Worktree: "feature/login", WorktreePath: "/repo/feature-login"}

	// 同一 (project, worktree) 已有活跃任务：拒绝，并指出占用者。
	_, err := s.Create(testCtx, same)
	assertCode(t, err, CodeActiveTaskExists)
	if !strings.Contains(err.Error(), first.TaskID) {
		t.Errorf("错误未指出占用中的任务: %v", err)
	}
	// 换 project 或换 worktree 都可以创建。
	mustCreate(t, s, "shop", "feature/pay")
	mustCreate(t, s, "blog", "feature/login")

	// BLOCKED 属于非终态，仍然占用该 worktree。
	fire(t, s, first.TaskID, fsm.EventStartDesign, "开始")
	fire(t, s, first.TaskID, fsm.EventNeedClarification, "需求不清")
	_, err = s.Create(testCtx, same)
	assertCode(t, err, CodeActiveTaskExists)

	// 推进到 DONE 后可以重新创建，且是新任务。
	resume(t, s, first.TaskID, fsm.StateDesigning)
	drive(t, s, first.TaskID, fsm.StateDone)
	second, err := s.Create(testCtx, same)
	if err != nil {
		t.Fatalf("DONE 后重新创建: %v", err)
	}
	if second.TaskID == first.TaskID || second.State != fsm.StateCreated {
		t.Errorf("重新创建的任务 = %+v", second)
	}

	// ABORTED 后同样可以重新创建。
	fire(t, s, second.TaskID, fsm.EventAbortTask, "放弃")
	if _, err := s.Create(testCtx, same); err != nil {
		t.Fatalf("ABORTED 后重新创建: %v", err)
	}
}

func TestCreateDuplicateTaskID(t *testing.T) {
	s := newTestStore(t)
	first := mustCreate(t, s, "shop", "wt-a")

	_, err := s.Create(testCtx, CreateInput{TaskID: first.TaskID, Project: "shop", Worktree: "wt-b", WorktreePath: "/repo/wt-b"})
	assertCode(t, err, fsm.CodeInvalidArgument)
	if !strings.Contains(err.Error(), first.TaskID) {
		t.Errorf("错误未指出冲突的 task_id: %v", err)
	}
}

func TestGetNotFound(t *testing.T) {
	s := newTestStore(t)
	_, err := s.Get(testCtx, "t-nope")
	assertCode(t, err, CodeTaskNotFound)
	_, err = s.GetByWorktree(testCtx, "shop", "wt")
	assertCode(t, err, CodeTaskNotFound)
}

func TestGetByWorktree(t *testing.T) {
	s := newTestStore(t)

	// 只有终态任务时，返回最近更新的那个。
	done := drive(t, s, mustCreate(t, s, "shop", "wt-1").TaskID, fsm.StateDone)
	got, err := s.GetByWorktree(testCtx, "shop", "wt-1")
	if err != nil || got.TaskID != done.TaskID {
		t.Fatalf("GetByWorktree = (%v, %v), want 终态任务 %s", got, err, done.TaskID)
	}

	// 出现活跃任务后优先返回活跃任务。
	active := mustCreate(t, s, "shop", "wt-1")
	got, err = s.GetByWorktree(testCtx, "shop", "wt-1")
	if err != nil || got.TaskID != active.TaskID {
		t.Fatalf("GetByWorktree = (%v, %v), want 活跃任务 %s", got, err, active.TaskID)
	}
	if !reflect.DeepEqual(got, active) {
		t.Errorf("GetByWorktree = %+v, want %+v", got, active)
	}

	// 不串到其他 project。
	_, err = s.GetByWorktree(testCtx, "blog", "wt-1")
	assertCode(t, err, CodeTaskNotFound)

	// 只剩终态任务时，返回最近更新的那一条：active 后完结，比 done 更新。
	aborted := fire(t, s, active.TaskID, fsm.EventAbortTask, "放弃")
	got, err = s.GetByWorktree(testCtx, "shop", "wt-1")
	if err != nil || got.TaskID != aborted.TaskID || got.State != fsm.StateAborted {
		t.Errorf("两条终态任务时 GetByWorktree = (%+v, %v), want 最近更新的 %s", got, err, aborted.TaskID)
	}
	if !reflect.DeepEqual(got, aborted) {
		t.Errorf("GetByWorktree = %+v, want %+v", got, aborted)
	}

	// 终态任务之间按 updated_at 排序，与插入顺序无关：更晚插入、但时间戳更早的任务不抢占。
	if err := rawInsertTask(t, s, "t-older", "shop", "wt-1", string(fsm.StateDone)); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetByWorktree(testCtx, "shop", "wt-1"); err != nil || got.TaskID != aborted.TaskID {
		t.Errorf("GetByWorktree = (%+v, %v), want updated_at 最新的 %s", got, err, aborted.TaskID)
	}
}

func briefIDs(items []TaskBrief) []string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.TaskID
	}
	return ids
}

func TestList(t *testing.T) {
	s := newTestStore(t)
	a := mustCreate(t, s, "shop", "wt-a")
	b := mustCreate(t, s, "blog", "wt-b")
	c := mustCreate(t, s, "shop", "wt-c")
	fire(t, s, c.TaskID, fsm.EventStartDesign, "开始") // c 最近更新

	tests := []struct {
		name   string
		filter Filter
		want   []string
	}{
		{"最近更新优先", Filter{Limit: 50}, []string{c.TaskID, b.TaskID, a.TaskID}},
		{"按 project 过滤", Filter{Project: "shop", Limit: 50}, []string{c.TaskID, a.TaskID}},
		{"按 worktree 过滤", Filter{Worktree: "wt-b", Limit: 50}, []string{b.TaskID}},
		{"按 state 过滤", Filter{State: fsm.StateDesigning, Limit: 50}, []string{c.TaskID}},
		{"active_only", Filter{ActiveOnly: true, Limit: 50}, []string{c.TaskID, b.TaskID, a.TaskID}},
		{"limit 截断", Filter{Limit: 1}, []string{c.TaskID}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.List(testCtx, tt.filter)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if ids := briefIDs(got); !reflect.DeepEqual(ids, tt.want) {
				t.Errorf("List = %v, want %v", ids, tt.want)
			}
		})
	}

	// 精简字段：不含 guards / evidence，metadata 只留摘要。
	got, err := s.List(testCtx, Filter{Worktree: "wt-a", Limit: 50})
	if err != nil || len(got) != 1 {
		t.Fatalf("List = (%v, %v)", got, err)
	}
	if want := (TaskBrief{TaskID: a.TaskID, Project: "shop", Worktree: "wt-a", WorktreePath: "/repo/wt-a",
		State: fsm.StateCreated, UpdatedAt: a.UpdatedAt, Metadata: map[string]any{"title": "任务 wt-a"}}); !reflect.DeepEqual(got[0], want) {
		t.Errorf("看板项 = %+v, want %+v", got[0], want)
	}

	// active_only 与 state 过滤在终态后的表现。
	drive(t, s, a.TaskID, fsm.StateDone) // a 现在最近更新
	for _, tt := range []struct {
		filter Filter
		want   []string
	}{
		{Filter{ActiveOnly: true, Limit: 50}, []string{c.TaskID, b.TaskID}},
		{Filter{State: fsm.StateDone, Limit: 50}, []string{a.TaskID}},
	} {
		got, err := s.List(testCtx, tt.filter)
		if err != nil {
			t.Fatalf("List(%+v): %v", tt.filter, err)
		}
		if ids := briefIDs(got); !reflect.DeepEqual(ids, tt.want) {
			t.Errorf("List(%+v) = %v, want %v", tt.filter, ids, tt.want)
		}
	}

	// 无匹配时返回空切片；非法参数被拒绝。
	got, err = s.List(testCtx, Filter{Project: "none", Limit: 50})
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("空结果 = (%v, %v), want 空切片", got, err)
	}
	for _, f := range []Filter{{Limit: 0}, {Limit: MaxListLimit + 1}, {Limit: 50, State: "FINISHED"}} {
		_, err := s.List(testCtx, f)
		assertCode(t, err, fsm.CodeInvalidArgument)
	}
}

func TestListMetadataSummary(t *testing.T) {
	s := newTestStore(t)
	_, err := s.Create(testCtx, CreateInput{
		Project:      "shop",
		Worktree:     "wt",
		WorktreePath: "/repo/wt",
		Evidence:     map[string]any{"secret": "不进入看板"},
		Metadata: map[string]any{
			"title": "登录改造", "priority": "P0", "points": 3, "blocked": true, "nothing": nil,
			"nested": map[string]any{"a": 1}, "list": []any{1}, "long_text": strings.Repeat("长", maxBriefRunes+10),
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	items, err := s.List(testCtx, Filter{Limit: 50})
	if err != nil || len(items) != 1 {
		t.Fatalf("List = (%v, %v)", items, err)
	}
	want := `{"blocked":true,"long_text":"` + strings.Repeat("长", maxBriefRunes) + `","points":3,"priority":"P0","title":"登录改造"}`
	if got := jsonText(t, items[0].Metadata); got != want {
		t.Errorf("metadata 摘要 = %s, want %s", got, want)
	}
}
