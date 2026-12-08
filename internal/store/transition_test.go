package store

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"state-maestro/internal/fsm"
)

func TestTransitionHappyPath(t *testing.T) {
	s := newTestStore(t)
	task := mustCreate(t, s, "shop", "feature/login")

	steps := []struct {
		event fsm.Event
		to    fsm.State
		actor fsm.Actor
	}{
		{fsm.EventStartDesign, fsm.StateDesigning, fsm.ActorLeader},
		{fsm.EventSpecReady, fsm.StateWaitSpecApproval, fsm.ActorDesigner},
		{fsm.EventSpecApproved, fsm.StateCoding, fsm.ActorUser},
		{fsm.EventCodeSubmitted, fsm.StateReviewing, fsm.ActorCoder},
		{fsm.EventReviewApproved, fsm.StateWaitFinalApproval, fsm.ActorReviewer},
		{fsm.EventFinalApproved, fsm.StateDone, fsm.ActorUser},
	}

	from := fsm.StateCreated
	updatedAt := task.UpdatedAt
	for i, st := range steps {
		summary := "第 " + strconv.Itoa(i+1) + " 步"
		got, rec := fireIn(t, s, task.TaskID, TransitionInput{
			Actor: st.actor,
			Step:  fsm.Step{Event: st.event, Summary: summary},
		})
		want := &Transition{
			TaskID:    task.TaskID,
			Seq:       i + 1,
			FromState: from,
			Event:     st.event,
			ToState:   st.to,
			Actor:     st.actor,
			Summary:   summary,
			CreatedAt: got.UpdatedAt,
		}
		if !reflect.DeepEqual(rec, want) {
			t.Errorf("轨迹记录 = %+v, want %+v", rec, want)
		}
		if got.State != st.to {
			t.Errorf("state = %s, want %s", got.State, st.to)
		}
		if got.UpdatedAt <= updatedAt {
			t.Errorf("updated_at = %s，应晚于上一次的 %s", got.UpdatedAt, updatedAt)
		}
		// 返回的快照与落库后读出的完全一致。
		persisted, err := s.Get(testCtx, task.TaskID)
		if err != nil || !reflect.DeepEqual(persisted, got) {
			t.Errorf("Get = (%+v, %v), want %+v", persisted, err, got)
		}
		from, updatedAt = st.to, got.UpdatedAt
	}

	traj, err := s.Trajectory(testCtx, task.TaskID, Page{Limit: 20})
	if err != nil {
		t.Fatalf("Trajectory: %v", err)
	}
	if traj.Total != len(steps) || len(traj.Items) != len(steps) {
		t.Fatalf("轨迹 = (total %d, %d 条), want %d 条", traj.Total, len(traj.Items), len(steps))
	}
	for i, item := range traj.Items {
		if item.Seq != i+1 || item.Event != steps[i].event {
			t.Errorf("第 %d 条轨迹 = %+v", i, item)
		}
	}
}

// 验收场景：非法状态跃迁被拦截——不改变状态、不写脏轨迹。
func TestTransitionIllegalIsAtomic(t *testing.T) {
	s := newTestStore(t)
	task := mustCreate(t, s, "shop", "wt")
	before, err := s.Get(testCtx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		in   TransitionInput
		code string
	}{
		{"状态与事件不匹配", TransitionInput{Step: fsm.Step{Event: fsm.EventSpecReady, Summary: "x"}}, fsm.CodeIllegalTransition},
		{"未知事件", TransitionInput{Step: fsm.Step{Event: "DEPLOY", Summary: "x"}}, fsm.CodeUnknownEvent},
		{"无关事件带 is_same_issue", TransitionInput{Step: fsm.Step{Event: fsm.EventStartDesign, Summary: "x", IsSameIssue: true}}, fsm.CodeInvalidArgument},
		{"非 HUMAN_RESUME 带 target_state", TransitionInput{Step: fsm.Step{Event: fsm.EventStartDesign, Summary: "x", TargetState: fsm.StateDesigning}}, fsm.CodeInvalidArgument},
		{"summary 为空", TransitionInput{Step: fsm.Step{Event: fsm.EventStartDesign, Summary: " "}}, fsm.CodeInvalidArgument},
		{"actor 非法", TransitionInput{Actor: "bot", Step: fsm.Step{Event: fsm.EventStartDesign, Summary: "x"}}, fsm.CodeInvalidArgument},
		{"patch 过大", TransitionInput{
			Step:          fsm.Step{Event: fsm.EventStartDesign, Summary: "x"},
			EvidencePatch: map[string]any{"log": strings.Repeat("x", maxObjectBytes+1)},
		}, fsm.CodeInvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, rec, err := s.Transition(testCtx, task.TaskID, tt.in)
			assertCode(t, err, tt.code)
			if rec != nil {
				t.Errorf("被拒绝的迁移仍返回了轨迹记录: %+v", rec)
			}
			after, err := s.Get(testCtx, task.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after, before) {
				t.Errorf("快照被修改: %+v -> %+v", before, after)
			}
			if n := countRows(t, s, "transitions", task.TaskID); n != 0 {
				t.Errorf("写入了 %d 条脏轨迹", n)
			}
		})
	}

	// 终态拒绝一切事件，包括 ABORT_TASK。
	drive(t, s, task.TaskID, fsm.StateDone)
	done, err := s.Get(testCtx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Transition(testCtx, task.TaskID, TransitionInput{Step: fsm.Step{Event: fsm.EventAbortTask, Summary: "x"}})
	assertCode(t, err, fsm.CodeIllegalTransition)
	after, err := s.Get(testCtx, task.TaskID)
	if err != nil || !reflect.DeepEqual(after, done) {
		t.Errorf("终态任务被修改: (%+v, %v)", after, err)
	}
	if n := countRows(t, s, "transitions", task.TaskID); n != 6 {
		t.Errorf("轨迹行数 = %d, want 6", n)
	}

	// 不存在的任务。
	_, _, err = s.Transition(testCtx, "t-nope", TransitionInput{Step: fsm.Step{Event: fsm.EventStartDesign, Summary: "x"}})
	assertCode(t, err, CodeTaskNotFound)
}

// 验收场景：合法的 REVIEW_REJECTED（不同问题）正常回退 CODING 并重置 code_retries。
func TestTransitionReviewRejectedResetsCodeRetries(t *testing.T) {
	s := newTestStore(t)
	task := drive(t, s, mustCreate(t, s, "shop", "wt").TaskID, fsm.StateCoding)

	fire(t, s, task.TaskID, fsm.EventCodeFailed, "编译失败")
	fire(t, s, task.TaskID, fsm.EventCodeFailed, "测试未过")
	if got := fire(t, s, task.TaskID, fsm.EventCodeSubmitted, "已修复并自测"); got.Guards.CodeRetries != 2 {
		t.Fatalf("CODE_SUBMITTED 前 code_retries = %d, want 2", got.Guards.CodeRetries)
	}

	got, rec := fireIn(t, s, task.TaskID, TransitionInput{
		Actor: fsm.ActorReviewer,
		Step:  fsm.Step{Event: fsm.EventReviewRejected, Summary: "边界未处理"},
	})
	if got.State != fsm.StateCoding {
		t.Errorf("state = %s, want CODING", got.State)
	}
	assertGuards(t, got.Guards, fsm.Guards{
		MaxCodeRetries:      3,
		ReviewBounces:       1,
		MaxReviewBounces:    3,
		LastReviewRejection: strPtr("边界未处理"),
	})
	want := &Transition{
		// 前置路径 3 步 + 2 次 CODE_FAILED + 1 次 CODE_SUBMITTED，本次是第 7 条轨迹。
		TaskID: task.TaskID, Seq: 7, FromState: fsm.StateReviewing,
		Event: fsm.EventReviewRejected, ToState: fsm.StateCoding, Actor: fsm.ActorReviewer,
		Summary: "边界未处理", CreatedAt: got.UpdatedAt,
	}
	if !reflect.DeepEqual(rec, want) {
		t.Errorf("轨迹记录 = %+v, want %+v", rec, want)
	}
}

// 验收场景：is_same_issue=true 时立刻熔断进入 BLOCKED。
func TestTransitionSameIssueBlocks(t *testing.T) {
	s := newTestStore(t)

	// CODE_FAILED：同一问题再次失败。
	coding := drive(t, s, mustCreate(t, s, "shop", "wt-code").TaskID, fsm.StateCoding)
	fire(t, s, coding.TaskID, fsm.EventCodeFailed, "空指针")
	got, _ := fireIn(t, s, coding.TaskID, TransitionInput{Step: fsm.Step{Event: fsm.EventCodeFailed, Summary: "空指针", IsSameIssue: true}})
	if got.State != fsm.StateBlocked {
		t.Errorf("CODE_FAILED 同一问题后 state = %s, want BLOCKED", got.State)
	}
	// 同一问题熔断时不再累加 code_retries：保留首次失败留下的 1。
	assertGuards(t, got.Guards, fsm.Guards{
		CodeRetries: 1, MaxCodeRetries: 3, MaxReviewBounces: 3,
		LastCodeError: strPtr("空指针"), BlockReason: strPtr("[CODE_STALLED] 空指针"),
	})

	// REVIEW_REJECTED：与上一轮同一问题连续打回。
	reviewing := drive(t, s, mustCreate(t, s, "shop", "wt-review").TaskID, fsm.StateReviewing)
	fire(t, s, reviewing.TaskID, fsm.EventReviewRejected, "边界未处理")
	fire(t, s, reviewing.TaskID, fsm.EventCodeSubmitted, "重新提交")
	got, _ = fireIn(t, s, reviewing.TaskID, TransitionInput{
		Actor: fsm.ActorReviewer,
		Step:  fsm.Step{Event: fsm.EventReviewRejected, Summary: "边界仍未处理", IsSameIssue: true},
	})
	if got.State != fsm.StateBlocked {
		t.Errorf("REVIEW_REJECTED 同一问题后 state = %s, want BLOCKED", got.State)
	}
	assertGuards(t, got.Guards, fsm.Guards{
		MaxCodeRetries: 3, ReviewBounces: 1, MaxReviewBounces: 3,
		LastReviewRejection: strPtr("边界未处理"), BlockReason: strPtr("[REVIEW_STALLED_SAME_ISSUE] 边界仍未处理"),
	})
}

// 验收场景：CODE_FAILED 与 REVIEW_REJECTED 达到上限时触发熔断。
// 两个阈值的边界一致：max_* = N 表示最多允许自动重试 / 打回 N 次，第 N+1 次触发时熔断。
func TestTransitionRetryLimits(t *testing.T) {
	s := newTestStore(t)

	// max_code_retries=3：前 3 次 CODE_FAILED 各放行一次重试，第 4 次熔断。
	coding := drive(t, s, mustCreate(t, s, "shop", "wt-code").TaskID, fsm.StateCoding)
	for i := 1; i <= 3; i++ {
		if got := fire(t, s, coding.TaskID, fsm.EventCodeFailed, "失败 "+strconv.Itoa(i)); got.State != fsm.StateCoding {
			t.Fatalf("第 %d 次 CODE_FAILED 后 state = %s, want CODING", i, got.State)
		}
	}
	got := fire(t, s, coding.TaskID, fsm.EventCodeFailed, "失败 4")
	if got.State != fsm.StateBlocked || got.Guards.CodeRetries != 3 {
		t.Errorf("第 4 次 CODE_FAILED 后 = (%s, code_retries=%d), want (BLOCKED, 3)", got.State, got.Guards.CodeRetries)
	}
	if reason := got.Guards.BlockReason; reason == nil || *reason != "[CODE_RETRY_EXCEEDED] 失败 4" {
		t.Errorf("block_reason = %v, want [CODE_RETRY_EXCEEDED] 失败 4", reason)
	}

	// max_review_bounces=3：第 4 次 REVIEW_REJECTED 熔断。
	reviewing := drive(t, s, mustCreate(t, s, "shop", "wt-review").TaskID, fsm.StateReviewing)
	for i := 1; i <= 3; i++ {
		if got := fire(t, s, reviewing.TaskID, fsm.EventReviewRejected, "打回 "+strconv.Itoa(i)); got.State != fsm.StateCoding {
			t.Fatalf("第 %d 次 REVIEW_REJECTED 后 state = %s, want CODING", i, got.State)
		}
		fire(t, s, reviewing.TaskID, fsm.EventCodeSubmitted, "重新提交 "+strconv.Itoa(i))
	}
	got = fire(t, s, reviewing.TaskID, fsm.EventReviewRejected, "打回 4")
	if got.State != fsm.StateBlocked || got.Guards.ReviewBounces != 3 {
		t.Errorf("第 4 次 REVIEW_REJECTED 后 = (%s, review_bounces=%d), want (BLOCKED, 3)", got.State, got.Guards.ReviewBounces)
	}
	if reason := got.Guards.BlockReason; reason == nil || *reason != "[REVIEW_BOUNCE_LIMIT] 打回 4" {
		t.Errorf("block_reason = %v, want [REVIEW_BOUNCE_LIMIT] 打回 4", reason)
	}
}

// 验收场景：阈值为 0 时不给自动重试 / 打回的机会，首次 CODE_FAILED / REVIEW_REJECTED 即熔断。
func TestTransitionZeroRetryLimits(t *testing.T) {
	s := newTestStore(t)
	strict := func(worktree string) *Task {
		task, err := s.Create(testCtx, CreateInput{
			Project: "shop", Worktree: worktree, WorktreePath: "/repo/" + worktree,
			MaxCodeRetries: intPtr(0), MaxReviewBounces: intPtr(0),
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}

	coding := drive(t, s, strict("wt-code").TaskID, fsm.StateCoding)
	got := fire(t, s, coding.TaskID, fsm.EventCodeFailed, "编译失败")
	if got.State != fsm.StateBlocked || got.Guards.CodeRetries != 0 {
		t.Errorf("max_code_retries=0 时首次 CODE_FAILED 后 = (%s, %+v), want (BLOCKED, code_retries=0)", got.State, got.Guards)
	}
	if reason := got.Guards.BlockReason; reason == nil || *reason != "[CODE_RETRY_EXCEEDED] 编译失败" {
		t.Errorf("block_reason = %v, want [CODE_RETRY_EXCEEDED] 编译失败", reason)
	}

	reviewing := drive(t, s, strict("wt-review").TaskID, fsm.StateReviewing)
	got = fire(t, s, reviewing.TaskID, fsm.EventReviewRejected, "边界未处理")
	if got.State != fsm.StateBlocked || got.Guards.ReviewBounces != 0 {
		t.Errorf("max_review_bounces=0 时首次 REVIEW_REJECTED 后 = (%s, %+v), want (BLOCKED, review_bounces=0)", got.State, got.Guards)
	}
	if reason := got.Guards.BlockReason; reason == nil || *reason != "[REVIEW_BOUNCE_LIMIT] 边界未处理" {
		t.Errorf("block_reason = %v, want [REVIEW_BOUNCE_LIMIT] 边界未处理", reason)
	}
}

// 验收场景：BLOCKED 经 HUMAN_RESUME 恢复及计数器重置。
func TestTransitionHumanResume(t *testing.T) {
	for _, target := range []fsm.State{fsm.StateDesigning, fsm.StateCoding, fsm.StateReviewing} {
		t.Run(string(target), func(t *testing.T) {
			s := newTestStore(t)
			task := drive(t, s, mustCreate(t, s, "shop", "wt").TaskID, fsm.StateCoding)
			var blocked *Task
			for i := 1; i <= 4; i++ {
				blocked = fire(t, s, task.TaskID, fsm.EventCodeFailed, "失败 "+strconv.Itoa(i))
			}
			if blocked.State != fsm.StateBlocked || blocked.Guards.CodeRetries != 3 {
				t.Fatalf("熔断后 = (%s, %+v)", blocked.State, blocked.Guards)
			}

			got, rec := fireIn(t, s, task.TaskID, TransitionInput{
				Actor: fsm.ActorUser,
				Step:  fsm.Step{Event: fsm.EventHumanResume, Summary: "人工已排障", TargetState: target},
			})
			if got.State != target {
				t.Errorf("state = %s, want %s", got.State, target)
			}
			assertGuards(t, got.Guards, fsm.NewGuards(3, 3))
			want := &Transition{
				// 前置路径 3 步 + 4 次 CODE_FAILED，本次是第 8 条轨迹。
				TaskID: task.TaskID, Seq: 8, FromState: fsm.StateBlocked, Event: fsm.EventHumanResume,
				ToState: target, Actor: fsm.ActorUser, Summary: "人工已排障", CreatedAt: got.UpdatedAt,
			}
			if !reflect.DeepEqual(rec, want) {
				t.Errorf("轨迹记录 = %+v, want %+v", rec, want)
			}
		})
	}

	// 非法 target_state 被拒绝且不落轨迹。
	s := newTestStore(t)
	task := mustCreate(t, s, "shop", "wt")
	fire(t, s, task.TaskID, fsm.EventStartDesign, "开始")
	fire(t, s, task.TaskID, fsm.EventNeedClarification, "需求不清")
	_, _, err := s.Transition(testCtx, task.TaskID, TransitionInput{
		Step: fsm.Step{Event: fsm.EventHumanResume, Summary: "x", TargetState: fsm.StateDone},
	})
	assertCode(t, err, fsm.CodeInvalidArgument)
	if n := countRows(t, s, "transitions", task.TaskID); n != 2 {
		t.Errorf("轨迹行数 = %d, want 2", n)
	}
}

// 验收场景：evidence_patch / metadata_patch 增量合并。
func TestTransitionPatchMerge(t *testing.T) {
	s := newTestStore(t)
	task, err := s.Create(testCtx, CreateInput{
		Project: "shop", Worktree: "wt", WorktreePath: "/repo/wt",
		Evidence: map[string]any{"spec_files": []any{"docs/a.md"}, "stale": "旧值"},
		Metadata: map[string]any{"title": "登录改造", "priority": "P0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	evidencePatch := map[string]any{
		"spec_files": []any{"docs/a.md", "docs/b.md"}, // 覆盖
		"git_ref":    "abc123",                        // 新增
		"stale":      nil,                             // 删除
	}
	metadataPatch := map[string]any{"priority": "P1"}
	evidenceBefore, metadataBefore := jsonText(t, evidencePatch), jsonText(t, metadataPatch)

	got, rec := fireIn(t, s, task.TaskID, TransitionInput{
		Step:          fsm.Step{Event: fsm.EventStartDesign, Summary: "开始设计"},
		EvidencePatch: evidencePatch,
		MetadataPatch: metadataPatch,
	})

	if want := `{"git_ref":"abc123","spec_files":["docs/a.md","docs/b.md"]}`; jsonText(t, got.Evidence) != want {
		t.Errorf("evidence = %s, want %s", jsonText(t, got.Evidence), want)
	}
	if want := `{"priority":"P1","title":"登录改造"}`; jsonText(t, got.Metadata) != want {
		t.Errorf("metadata = %s, want %s", jsonText(t, got.Metadata), want)
	}
	// evidence_delta 记录增量原文（含表示删除的 null）；metadata 变更不进入轨迹。
	if want := `{"git_ref":"abc123","spec_files":["docs/a.md","docs/b.md"],"stale":null}`; jsonText(t, rec.EvidenceDelta) != want {
		t.Errorf("evidence_delta = %s, want %s", jsonText(t, rec.EvidenceDelta), want)
	}
	// 入参未被修改。
	if jsonText(t, evidencePatch) != evidenceBefore || jsonText(t, metadataPatch) != metadataBefore {
		t.Error("入参 patch 被修改")
	}
	// 落库后再次读取一致；未带 patch 的迁移 evidence_delta 为空。
	persisted, err := s.Get(testCtx, task.TaskID)
	if err != nil || !reflect.DeepEqual(persisted, got) {
		t.Errorf("Get = (%+v, %v), want %+v", persisted, err, got)
	}
	next, rec := fireIn(t, s, task.TaskID, TransitionInput{Step: fsm.Step{Event: fsm.EventSpecReady, Summary: "设计完成"}})
	if rec.EvidenceDelta != nil || jsonText(t, next.Evidence) != jsonText(t, got.Evidence) {
		t.Errorf("未带 patch 的迁移: evidence_delta = %v, evidence = %s", rec.EvidenceDelta, jsonText(t, next.Evidence))
	}
	// evidence_delta 经 Trajectory 读回后与提交的增量一致；未带 patch 的那条为空。
	traj, err := s.Trajectory(testCtx, task.TaskID, Page{Limit: 20})
	if err != nil || len(traj.Items) != 2 {
		t.Fatalf("Trajectory = (%+v, %v), want 2 条", traj, err)
	}
	if want := `{"git_ref":"abc123","spec_files":["docs/a.md","docs/b.md"],"stale":null}`; jsonText(t, traj.Items[0].EvidenceDelta) != want {
		t.Errorf("读回的 evidence_delta = %s, want %s", jsonText(t, traj.Items[0].EvidenceDelta), want)
	}
	if traj.Items[1].EvidenceDelta != nil {
		t.Errorf("未带 patch 的轨迹读回的 evidence_delta = %v, want nil", traj.Items[1].EvidenceDelta)
	}
}

// 验收场景：fsm_get_trajectory 分页查询。
func TestTrajectoryPagination(t *testing.T) {
	s := newTestStore(t)
	task := mustCreate(t, s, "shop", "wt")
	fire(t, s, task.TaskID, fsm.EventStartDesign, "开始")
	fire(t, s, task.TaskID, fsm.EventNeedClarification, "需求不清")
	// BLOCKED 下的 PROTOCOL_ERROR 是自迁移，可重复追加轨迹。
	const extra = 28
	for i := 1; i <= extra; i++ {
		fire(t, s, task.TaskID, fsm.EventProtocolError, "协议错误 "+strconv.Itoa(i))
	}
	const total = 2 + extra

	tests := []struct {
		name string
		page Page
		want []int // 期望的 seq 序列
	}{
		{"默认升序首页", Page{Limit: 10}, seqs(1, 10)},
		{"升序末页", Page{Limit: 10, Offset: total - 5}, seqs(total-4, total)},
		{"越界为空", Page{Limit: 10, Offset: total}, []int{}},
		{"降序首页", Page{Limit: 5, Desc: true}, seqs(total, total-4)},
		{"降序末页", Page{Limit: 10, Offset: total - 2, Desc: true}, []int{2, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.Trajectory(testCtx, task.TaskID, tt.page)
			if err != nil {
				t.Fatalf("Trajectory: %v", err)
			}
			if got.Total != total {
				t.Errorf("total = %d, want %d", got.Total, total)
			}
			if ids := itemSeqs(got.Items); !reflect.DeepEqual(ids, tt.want) {
				t.Errorf("seq 序列 = %v, want %v", ids, tt.want)
			}
			for _, item := range got.Items {
				if item.EvidenceDelta != nil {
					t.Errorf("第 %d 条轨迹的 evidence_delta = %v, want nil", item.Seq, item.EvidenceDelta)
				}
			}
		})
	}

	// 轨迹内容逐条正确（抽查第 1、2 条与末条）。
	all, err := s.Trajectory(testCtx, task.TaskID, Page{Limit: MaxTrajectoryLimit})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Items) != total {
		t.Fatalf("全量轨迹 = %d 条, want %d", len(all.Items), total)
	}
	want := map[int]Transition{
		1:     {TaskID: task.TaskID, Seq: 1, FromState: fsm.StateCreated, Event: fsm.EventStartDesign, ToState: fsm.StateDesigning, Actor: fsm.ActorLeader, Summary: "开始", CreatedAt: all.Items[0].CreatedAt},
		2:     {TaskID: task.TaskID, Seq: 2, FromState: fsm.StateDesigning, Event: fsm.EventNeedClarification, ToState: fsm.StateBlocked, Actor: fsm.ActorLeader, Summary: "需求不清", CreatedAt: all.Items[1].CreatedAt},
		total: {TaskID: task.TaskID, Seq: total, FromState: fsm.StateBlocked, Event: fsm.EventProtocolError, ToState: fsm.StateBlocked, Actor: fsm.ActorLeader, Summary: "协议错误 28", CreatedAt: all.Items[total-1].CreatedAt},
	}
	for seq, w := range want {
		if !reflect.DeepEqual(all.Items[seq-1], w) {
			t.Errorf("第 %d 条轨迹 = %+v, want %+v", seq, all.Items[seq-1], w)
		}
	}

	// 参数校验与任务不存在。
	for _, p := range []Page{{Limit: 0}, {Limit: MaxTrajectoryLimit + 1}, {Limit: 20, Offset: -1}} {
		_, err := s.Trajectory(testCtx, task.TaskID, p)
		assertCode(t, err, fsm.CodeInvalidArgument)
	}
	_, err = s.Trajectory(testCtx, "t-nope", Page{Limit: 20})
	assertCode(t, err, CodeTaskNotFound)
}

// seqs 返回 [from, to] 的连续序号；from > to 时降序。
func seqs(from, to int) []int {
	out := []int{}
	step := 1
	if to < from {
		step = -1
	}
	for i := from; (step > 0 && i <= to) || (step < 0 && i >= to); i += step {
		out = append(out, i)
	}
	return out
}

func itemSeqs(items []Transition) []int {
	out := make([]int, len(items))
	for i, it := range items {
		out[i] = it.Seq
	}
	return out
}
