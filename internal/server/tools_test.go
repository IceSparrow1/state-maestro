package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// assertView 校验快照的状态与给 leader 的指引。
func assertView(t *testing.T, v stateView, state, action, nextBot string) {
	t.Helper()
	if v.State != state {
		t.Errorf("state = %s, want %s", v.State, state)
	}
	if string(v.Action) != action {
		t.Errorf("action = %s, want %s", v.Action, action)
	}
	if (v.NextBot == nil) != (nextBot == "") || (nextBot != "" && *v.NextBot != nextBot) {
		t.Errorf("next_bot = %v, want %q", v.NextBot, nextBot)
	}
	if v.Instruction == "" {
		t.Error("instruction 为空")
	}
}

func taskIDs(items []taskBrief) []string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.TaskID
	}
	return ids
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// 工具定义经内存传输与 Streamable HTTP 拿到的应当一致：外部客户端看到的就是同一份 schema。
func TestListTools(t *testing.T) {
	t.Run("内存传输", func(t *testing.T) { assertToolSchemas(t, newRig(t).cs) })
	t.Run("Streamable HTTP", func(t *testing.T) {
		rig, _ := newHTTPRig(t, "/mcp", "")
		assertToolSchemas(t, rig.cs)
	})
}

func assertToolSchemas(t *testing.T, cs *mcp.ClientSession) {
	t.Helper()
	res, err := cs.ListTools(testCtx, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := []struct {
		name     string
		params   []string // 入参（全部列在这里）
		required []string
		readOnly bool
	}{
		{"fsm_create", []string{"project", "worktree", "worktree_path", "task_id", "evidence", "metadata", "max_code_retries", "max_review_bounces"},
			[]string{"project", "worktree", "worktree_path"}, false},
		{"fsm_get_state", []string{"task_id", "project", "worktree"}, nil, true},
		{"fsm_transition", []string{"task_id", "event", "summary", "actor", "is_same_issue", "target_state", "evidence_patch", "metadata_patch"},
			[]string{"task_id", "event", "summary"}, false},
		{"fsm_get_trajectory", []string{"task_id", "limit", "offset", "order"}, []string{"task_id"}, true},
		{"fsm_list_tasks", []string{"project", "worktree", "state", "active_only", "limit"}, nil, true},
	}
	if len(res.Tools) != len(want) {
		t.Fatalf("工具数 = %d, want %d", len(res.Tools), len(want))
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		byName[tool.Name] = tool
	}

	for _, w := range want {
		tool, ok := byName[w.name]
		if !ok {
			t.Errorf("缺少工具 %s", w.name)
			continue
		}
		if tool.Description == "" {
			t.Errorf("%s 缺少描述", w.name)
		}
		if readOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint; readOnly != w.readOnly {
			t.Errorf("%s 的 readOnlyHint = %v, want %v", w.name, tool.Annotations, w.readOnly)
		}

		var schema struct {
			Type                 string                     `json:"type"`
			Properties           map[string]json.RawMessage `json:"properties"`
			Required             []string                   `json:"required"`
			AdditionalProperties *bool                      `json:"additionalProperties"`
		}
		raw, _ := json.Marshal(tool.InputSchema)
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("%s 的 inputSchema 无法解码: %v", w.name, err)
		}
		if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
			t.Errorf("%s 的 inputSchema = %s, want type=object 且禁止额外属性", w.name, raw)
		}
		if !slices.Equal(schema.Required, w.required) {
			t.Errorf("%s 的 required = %v, want %v", w.name, schema.Required, w.required)
		}
		if got := sortedKeysAny(schema.Properties); !slices.Equal(got, sortedCopy(w.params)) {
			t.Errorf("%s 的入参 = %v, want %v", w.name, got, w.params)
		}
		for _, p := range w.required {
			if prop := schema.Properties[p]; !strings.Contains(string(prop), `"description"`) {
				t.Errorf("%s 的入参 %s 缺少说明: %s", w.name, p, prop)
			}
		}
		if tool.OutputSchema == nil {
			t.Errorf("%s 未声明 outputSchema", w.name)
		}
	}

	// 枚举型入参带标准 enum：取值与顺序直接取自状态机定义，Agent 客户端可据此做结构化约束解码。
	enums := []struct {
		tool, param string
		want        []string
	}{
		{"fsm_transition", "event", []string{
			"START_DESIGN", "SPEC_READY", "NEED_CLARIFICATION", "SPEC_APPROVED", "SPEC_REJECTED",
			"CODE_SUBMITTED", "CODE_FAILED", "SPEC_DEFECT", "REVIEW_APPROVED", "REVIEW_REJECTED",
			"FINAL_APPROVED", "FINAL_REJECTED_TO_CODE", "FINAL_REJECTED_TO_DESIGN",
			"HUMAN_RESUME", "PROTOCOL_ERROR", "ABORT_TASK"}},
		{"fsm_transition", "actor", []string{"leader", "designer", "coder", "reviewer", "user"}},
		{"fsm_transition", "target_state", []string{"DESIGNING", "CODING", "REVIEWING"}},
		{"fsm_get_trajectory", "order", []string{"asc", "desc"}},
		{"fsm_list_tasks", "state", []string{
			"CREATED", "DESIGNING", "WAIT_SPEC_APPROVAL", "CODING", "REVIEWING", "WAIT_FINAL_APPROVAL", "BLOCKED", "DONE", "ABORTED"}},
	}
	type propSchema struct {
		Type        json.RawMessage       `json:"type"` // 既可能是 "string"，也可能是 ["null", "integer"] 这类数组
		Enum        []string              `json:"enum"`
		Description string                `json:"description"`
		Properties  map[string]propSchema `json:"properties"`
	}
	propsOf := func(schema any) map[string]propSchema {
		var decoded struct {
			Properties map[string]propSchema `json:"properties"`
		}
		raw, _ := json.Marshal(schema)
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("schema 无法解码: %v\n%s", err, raw)
		}
		return decoded.Properties
	}
	withEnum := 0
	for _, tool := range res.Tools {
		for _, p := range propsOf(tool.InputSchema) {
			if len(p.Enum) > 0 {
				withEnum++
			}
		}
	}
	if withEnum != len(enums) {
		t.Errorf("带 enum 的入参共 %d 个, want %d", withEnum, len(enums))
	}
	for _, e := range enums {
		p, ok := propsOf(byName[e.tool].InputSchema)[e.param]
		if !ok {
			t.Errorf("%s 缺少入参 %s", e.tool, e.param)
			continue
		}
		if !slices.Equal(p.Enum, e.want) || string(p.Type) != `"string"` {
			t.Errorf("%s.%s = (type %s, enum %v), want (string, %v)", e.tool, e.param, p.Type, p.Enum, e.want)
		}
	}

	// 列表字段为空时返回 []，outputSchema 因此声明为纯 array，不含 null。
	for _, w := range []struct{ tool, field string }{
		{"fsm_get_trajectory", "items"}, {"fsm_list_tasks", "tasks"},
	} {
		if typ := string(propsOf(byName[w.tool].OutputSchema)[w.field].Type); typ != `"array"` {
			t.Errorf("%s 的 outputSchema.%s.type = %s, want \"array\"", w.tool, w.field, typ)
		}
	}

	// 两个阈值的说明写明统一后的边界：max_* = N 即最多允许 N 次，0 表示首次即熔断；入参与出参都要有。
	assertThresholdDoc := func(where, desc string) {
		t.Helper()
		if !strings.Contains(desc, "最多允许") || !strings.Contains(desc, "已达到该值则熔断") || !strings.Contains(desc, "首次") {
			t.Errorf("%s 的说明 = %q, want 写明「最多允许 N 次 / 已达到即熔断 / 首次即熔断」", where, desc)
		}
	}
	create := propsOf(byName["fsm_create"].InputSchema)
	assertThresholdDoc("fsm_create.max_code_retries", create["max_code_retries"].Description)
	assertThresholdDoc("fsm_create.max_review_bounces", create["max_review_bounces"].Description)
	for _, name := range []string{"fsm_create", "fsm_get_state", "fsm_transition"} {
		guards := propsOf(byName[name].OutputSchema)["guards"].Properties
		assertThresholdDoc(name+".guards.max_code_retries", guards["max_code_retries"].Description)
		assertThresholdDoc(name+".guards.max_review_bounces", guards["max_review_bounces"].Description)
	}
}

func sortedKeysAny(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

// 验收场景：完整正向闭环。
func TestFullLifecycle(t *testing.T) {
	rig := newRig(t)

	var created stateView
	rig.ok("fsm_create", map[string]any{
		"project": "shop", "worktree": "feature/login", "worktree_path": "/repo/feature-login",
		"metadata": map[string]any{"title": "登录改造"},
		"evidence": map[string]any{"spec_files": []any{"docs/spec.md"}},
	}, &created)

	if created.TaskID == "" || created.Project != "shop" || created.Worktree != "feature/login" ||
		created.WorktreePath != "/repo/feature-login" {
		t.Errorf("创建结果的业务锚点异常: %+v", created)
	}
	assertView(t, created, "CREATED", "DISPATCH_BOT", "designer")
	if created.Guards.MaxCodeRetries != 3 || created.Guards.MaxReviewBounces != 3 {
		t.Errorf("默认阈值 = %+v", created.Guards)
	}
	if created.Guards.BlockReason != nil || created.Guards.LastCodeError != nil || created.Guards.LastReviewRejection != nil {
		t.Errorf("新任务的 guards 不应有熔断/错误锚点: %+v", created.Guards)
	}
	if len(created.Evidence) != 1 || created.Metadata["title"] != "登录改造" {
		t.Errorf("evidence = %v, metadata = %v", created.Evidence, created.Metadata)
	}
	if created.CreatedAt == "" || created.UpdatedAt != created.CreatedAt {
		t.Errorf("时间戳异常: %s / %s", created.CreatedAt, created.UpdatedAt)
	}

	steps := []struct {
		event, from, to, action, nextBot string
	}{
		{"START_DESIGN", "CREATED", "DESIGNING", "DISPATCH_BOT", "designer"},
		{"SPEC_READY", "DESIGNING", "WAIT_SPEC_APPROVAL", "WAIT_USER", ""},
		{"SPEC_APPROVED", "WAIT_SPEC_APPROVAL", "CODING", "DISPATCH_BOT", "coder"},
		{"CODE_SUBMITTED", "CODING", "REVIEWING", "DISPATCH_BOT", "reviewer"},
		{"REVIEW_APPROVED", "REVIEWING", "WAIT_FINAL_APPROVAL", "WAIT_USER", ""},
		{"FINAL_APPROVED", "WAIT_FINAL_APPROVAL", "DONE", "DONE", ""},
	}
	id := created.TaskID
	for i, st := range steps {
		got := rig.fire(id, st.event, "第 "+st.event)
		assertView(t, got.stateView, st.to, st.action, st.nextBot)
		if got.FromState != st.from || got.Event != st.event || got.Seq != i+1 {
			t.Errorf("%s: from_state = %s, event = %s, seq = %d", st.event, got.FromState, got.Event, got.Seq)
		}
		if got.TaskID != id || got.Project != "shop" || got.CreatedAt != created.CreatedAt {
			t.Errorf("%s: 快照丢失业务锚点 %+v", st.event, got.stateView)
		}
	}

	// 终态拒绝一切事件。
	rig.fails("ILLEGAL_TRANSITION", "fsm_transition", map[string]any{"task_id": id, "event": "ABORT_TASK", "summary": "x"})

	// fsm_get_state：按 task_id 与按 (project, worktree) 读到同一个任务。
	var byID, byWorktree stateView
	rig.ok("fsm_get_state", map[string]any{"task_id": id}, &byID)
	rig.ok("fsm_get_state", map[string]any{"project": "shop", "worktree": "feature/login"}, &byWorktree)
	assertView(t, byID, "DONE", "DONE", "")
	if byID.TaskID != id || byWorktree.TaskID != id || byID.CreatedAt != created.CreatedAt || byID.UpdatedAt <= created.UpdatedAt {
		t.Errorf("get_state: byID = %+v, byWorktree = %+v", byID, byWorktree)
	}

	// 轨迹完整记录 6 次跃迁。
	var traj trajectoryResult
	rig.ok("fsm_get_trajectory", map[string]any{"task_id": id}, &traj)
	if traj.Total != len(steps) || len(traj.Items) != len(steps) {
		t.Fatalf("轨迹 = (total %d, %d 条), want %d 条", traj.Total, len(traj.Items), len(steps))
	}
	for i, st := range steps {
		it := traj.Items[i]
		if it.Seq != i+1 || it.FromState != st.from || it.Event != st.event || it.ToState != st.to ||
			it.Actor != "leader" || it.Summary != "第 "+st.event || it.CreatedAt == "" {
			t.Errorf("第 %d 条轨迹 = %+v", i+1, it)
		}
	}

	// 完结后同一 worktree 可以重新创建。
	rig.createTask("shop", "feature/login")
}

func TestCreateRejectsDuplicateActiveTask(t *testing.T) {
	rig := newRig(t)
	id := rig.createTask("shop", "feature/login")

	msg := rig.fails("ACTIVE_TASK_EXISTS", "fsm_create", map[string]any{
		"project": "shop", "worktree": "feature/login", "worktree_path": "/repo/feature-login",
	})
	if !strings.Contains(msg, id) {
		t.Errorf("错误未指出占用中的任务: %s", msg)
	}
	rig.createTask("shop", "feature/pay") // 其他 worktree 不受影响

	var got listResult
	rig.ok("fsm_list_tasks", map[string]any{"project": "shop"}, &got)
	if got.Count != 2 {
		t.Errorf("被拒绝的创建仍落了库: count = %d", got.Count)
	}

	// 自定义 task_id 重复。
	rig.fails("INVALID_ARGUMENT", "fsm_create", map[string]any{
		"task_id": id, "project": "blog", "worktree": "wt", "worktree_path": "/repo/wt",
	})

	// 完结后可以重新创建。
	rig.drive(id, "DONE")
	var recreated stateView
	rig.ok("fsm_create", map[string]any{
		"project": "shop", "worktree": "feature/login", "worktree_path": "/repo/feature-login",
	}, &recreated)
	assertView(t, recreated, "CREATED", "DISPATCH_BOT", "designer")
	if recreated.TaskID == id {
		t.Error("重新创建的任务复用了旧 task_id")
	}
}

// 验收场景：非法状态跃迁被拦截，状态不变且不写脏轨迹。
func TestTransitionRejectedLeavesNoTrace(t *testing.T) {
	rig := newRig(t)
	id := rig.createTask("shop", "wt")
	step := func(extra map[string]any) map[string]any {
		args := map[string]any{"task_id": id, "event": "START_DESIGN", "summary": "x"}
		for k, v := range extra {
			args[k] = v
		}
		return args
	}

	msg := rig.fails("ILLEGAL_TRANSITION", "fsm_transition", step(map[string]any{"event": "SPEC_READY"}))
	if !strings.Contains(msg, "可用事件: START_DESIGN, PROTOCOL_ERROR, ABORT_TASK") {
		t.Errorf("错误未列出可用事件: %s", msg)
	}
	rig.fails("INVALID_ARGUMENT", "fsm_transition", step(map[string]any{"is_same_issue": true}))
	rig.fails("INVALID_ARGUMENT", "fsm_transition", step(map[string]any{"target_state": "DESIGNING"}))
	rig.fails("INVALID_ARGUMENT", "fsm_transition", step(map[string]any{"summary": "  "}))
	rig.fails("TASK_NOT_FOUND", "fsm_transition", map[string]any{"task_id": "t-nope", "event": "ABORT_TASK", "summary": "x"})
	rig.fails("INVALID_ARGUMENT", "fsm_transition", map[string]any{"task_id": "", "event": "ABORT_TASK", "summary": "x"})

	var got stateView
	rig.ok("fsm_get_state", map[string]any{"task_id": id}, &got)
	assertView(t, got, "CREATED", "DISPATCH_BOT", "designer")

	var traj trajectoryResult
	rig.ok("fsm_get_trajectory", map[string]any{"task_id": id}, &traj)
	if traj.Total != 0 || len(traj.Items) != 0 {
		t.Errorf("被拒绝的迁移写了脏轨迹: %+v", traj)
	}
}

// 验收场景：is_same_issue 立即熔断、达到上限熔断、HUMAN_RESUME 恢复。
func TestGuardsSurfaceToLeader(t *testing.T) {
	rig := newRig(t)
	var got transitionView

	// 同一问题再次失败：立即熔断。
	stalled := rig.createTask("shop", "wt-stalled")
	rig.drive(stalled, "CODING")
	rig.fire(stalled, "CODE_FAILED", "空指针")
	rig.ok("fsm_transition", map[string]any{
		"task_id": stalled, "event": "CODE_FAILED", "summary": "空指针", "is_same_issue": true,
	}, &got)
	assertView(t, got.stateView, "BLOCKED", "WAIT_USER", "")
	if got.Guards.BlockReason == nil || *got.Guards.BlockReason != "[CODE_STALLED] 空指针" {
		t.Errorf("block_reason = %v", got.Guards.BlockReason)
	}

	// 开发失败达到上限：max_code_retries=3 表示最多允许自动重试 3 次，第 4 次失败熔断。
	exhausted := rig.createTask("shop", "wt-exhausted")
	rig.drive(exhausted, "CODING")
	for i := 1; i <= 3; i++ {
		got := rig.fire(exhausted, "CODE_FAILED", "编译失败")
		assertView(t, got.stateView, "CODING", "DISPATCH_BOT", "coder")
		if got.Guards.CodeRetries != i {
			t.Fatalf("第 %d 次 CODE_FAILED 后 code_retries = %d, want %d", i, got.Guards.CodeRetries, i)
		}
	}
	got = rig.fire(exhausted, "CODE_FAILED", "编译失败")
	assertView(t, got.stateView, "BLOCKED", "WAIT_USER", "")
	if got.Guards.BlockReason == nil || *got.Guards.BlockReason != "[CODE_RETRY_EXCEEDED] 编译失败" || got.Guards.CodeRetries != 3 {
		t.Errorf("熔断后 guards = %+v", got.Guards)
	}

	// 审查打回：不同问题正常回退并重置 code_retries，同一问题立即熔断。
	bounced := rig.createTask("shop", "wt-bounced")
	rig.drive(bounced, "CODING")
	rig.fire(bounced, "CODE_FAILED", "失败")
	got = rig.fire(bounced, "CODE_SUBMITTED", "提交")
	rig.ok("fsm_transition", map[string]any{
		"task_id": bounced, "event": "REVIEW_REJECTED", "summary": "边界未处理", "actor": "reviewer",
	}, &got)
	assertView(t, got.stateView, "CODING", "DISPATCH_BOT", "coder")
	if got.Guards.CodeRetries != 0 || got.Guards.ReviewBounces != 1 || *got.Guards.LastReviewRejection != "边界未处理" {
		t.Errorf("打回后 guards = %+v", got.Guards)
	}
	rig.fire(bounced, "CODE_SUBMITTED", "重新提交")
	rig.ok("fsm_transition", map[string]any{
		"task_id": bounced, "event": "REVIEW_REJECTED", "summary": "边界仍未处理", "is_same_issue": true, "actor": "reviewer",
	}, &got)
	assertView(t, got.stateView, "BLOCKED", "WAIT_USER", "")
	if got.Guards.BlockReason == nil || *got.Guards.BlockReason != "[REVIEW_STALLED_SAME_ISSUE] 边界仍未处理" {
		t.Errorf("block_reason = %v", got.Guards.BlockReason)
	}

	// 人工恢复：清空熔断原因，回到指定状态。
	rig.ok("fsm_transition", map[string]any{
		"task_id": exhausted, "event": "HUMAN_RESUME", "summary": "已修复", "target_state": "CODING", "actor": "user",
	}, &got)
	assertView(t, got.stateView, "CODING", "DISPATCH_BOT", "coder")
	if got.Guards.BlockReason != nil || got.Guards.CodeRetries != 0 || got.FromState != "BLOCKED" || got.Event != "HUMAN_RESUME" {
		t.Errorf("恢复后 = %s, guards = %+v", got.FromState, got.Guards)
	}
}

func TestBlockedByExplicitEvents(t *testing.T) {
	rig := newRig(t)
	var got transitionView

	id := rig.createTask("shop", "wt-clarify")
	rig.fire(id, "START_DESIGN", "开始")
	rig.ok("fsm_transition", map[string]any{"task_id": id, "event": "NEED_CLARIFICATION", "summary": "需求不清", "actor": "designer"}, &got)
	assertView(t, got.stateView, "BLOCKED", "WAIT_USER", "")
	if got.Guards.BlockReason == nil || *got.Guards.BlockReason != "需求不清" {
		t.Errorf("block_reason = %v, want 需求不清", got.Guards.BlockReason)
	}

	id = rig.createTask("shop", "wt-defect")
	rig.drive(id, "CODING")
	got = rig.fire(id, "SPEC_DEFECT", "Spec 漏了幂等要求")
	assertView(t, got.stateView, "BLOCKED", "WAIT_USER", "")
	if got.Guards.BlockReason == nil || *got.Guards.BlockReason != "Spec 漏了幂等要求" {
		t.Errorf("block_reason = %v", got.Guards.BlockReason)
	}

	// 任意非终态可 PROTOCOL_ERROR / ABORT_TASK。
	id = rig.createTask("shop", "wt-abort")
	rig.fire(id, "START_DESIGN", "开始")
	got = rig.fire(id, "PROTOCOL_ERROR", "coder 输出无法解析")
	assertView(t, got.stateView, "BLOCKED", "WAIT_USER", "")
	rig.ok("fsm_transition", map[string]any{"task_id": id, "event": "ABORT_TASK", "summary": "放弃"}, &got)
	assertView(t, got.stateView, "ABORTED", "DONE", "")
}

func TestGetStateLookups(t *testing.T) {
	rig := newRig(t)
	id := rig.createTask("shop", "wt")

	var raw map[string]any
	rig.ok("fsm_get_state", map[string]any{"project": "shop", "worktree": "wt"}, &raw)
	if raw["task_id"] != id {
		t.Errorf("按 (project, worktree) 读到 %v, want %s", raw["task_id"], id)
	}
	// 轻量快照：只有约定的 13 个字段，不含轨迹。
	want := []string{"action", "created_at", "evidence", "guards", "instruction", "metadata", "next_bot",
		"project", "state", "task_id", "updated_at", "worktree", "worktree_path"}
	if keys := sortedKeys(raw); !slices.Equal(keys, want) {
		t.Errorf("fsm_get_state 的字段 = %v, want %v", keys, want)
	}
	guards, _ := raw["guards"].(map[string]any)
	if want := []string{"block_reason", "code_retries", "last_code_error", "last_review_rejection",
		"max_code_retries", "max_review_bounces", "review_bounces"}; !slices.Equal(sortedKeys(guards), want) {
		t.Errorf("guards 的字段 = %v, want %v", sortedKeys(guards), want)
	}

	rig.fails("INVALID_ARGUMENT", "fsm_get_state", map[string]any{"project": "shop"})
	rig.fails("INVALID_ARGUMENT", "fsm_get_state", map[string]any{"worktree": "wt"})
	rig.fails("INVALID_ARGUMENT", "fsm_get_state", map[string]any{})
	rig.fails("TASK_NOT_FOUND", "fsm_get_state", map[string]any{"project": "shop", "worktree": "nope"})
	rig.fails("TASK_NOT_FOUND", "fsm_get_state", map[string]any{"task_id": "t-nope"})
}

// 验收场景：evidence_patch / metadata_patch 增量合并与 fsm_get_trajectory 分页。
func TestPatchMergeAndTrajectory(t *testing.T) {
	rig := newRig(t)
	id := rig.createTask("shop", "wt")

	var got transitionView
	rig.ok("fsm_transition", map[string]any{
		"task_id": id, "event": "START_DESIGN", "summary": "开始设计",
		"evidence_patch": map[string]any{"spec_files": []any{"docs/spec.md"}, "git_ref": "abc123"},
		"metadata_patch": map[string]any{"priority": "P0"},
	}, &got)
	if got.Evidence["git_ref"] != "abc123" || got.Metadata["priority"] != "P0" || got.Metadata["title"] != "任务 wt" {
		t.Errorf("合并后 evidence = %v, metadata = %v", got.Evidence, got.Metadata)
	}
	// 值为 null 表示删除该键。
	rig.ok("fsm_transition", map[string]any{
		"task_id": id, "event": "SPEC_READY", "summary": "设计完成",
		"evidence_patch": map[string]any{"git_ref": nil, "review_file": "docs/review.md"},
	}, &got)
	if _, ok := got.Evidence["git_ref"]; ok || got.Evidence["review_file"] != "docs/review.md" {
		t.Errorf("删除键后 evidence = %v", got.Evidence)
	}

	// 降序首页：最新的一条，evidence_delta 是本次提交的增量原文。
	var traj trajectoryResult
	rig.ok("fsm_get_trajectory", map[string]any{"task_id": id, "order": "desc", "limit": 1}, &traj)
	if traj.Total != 2 || len(traj.Items) != 1 || traj.Order != "desc" || traj.Limit != 1 || traj.Offset != 0 {
		t.Errorf("降序首页 = %+v", traj)
	}
	if it := traj.Items[0]; it.Seq != 2 || it.Event != "SPEC_READY" || it.FromState != "DESIGNING" ||
		it.ToState != "WAIT_SPEC_APPROVAL" || it.Actor != "leader" || it.Summary != "设计完成" || it.CreatedAt == "" {
		t.Errorf("第 2 条轨迹 = %+v", it)
	}
	if delta, ok := traj.Items[0].EvidenceDelta.(map[string]any); !ok || delta["git_ref"] != nil || delta["review_file"] != "docs/review.md" {
		t.Errorf("第 2 条轨迹的 evidence_delta = %v, want {git_ref: null, review_file}", traj.Items[0].EvidenceDelta)
	}

	// 升序第 2 页。
	rig.ok("fsm_get_trajectory", map[string]any{"task_id": id, "offset": 1, "limit": 1}, &traj)
	if it := traj.Items[0]; it.Seq != 2 || len(traj.Items) != 1 || traj.Total != 2 || traj.Order != "asc" {
		t.Errorf("升序第 2 页 = %+v", traj)
	}
	// 升序首页。
	rig.ok("fsm_get_trajectory", map[string]any{"task_id": id, "limit": 1}, &traj)
	if delta, ok := traj.Items[0].EvidenceDelta.(map[string]any); !ok || delta["git_ref"] != "abc123" {
		t.Errorf("第 1 条轨迹的 evidence_delta = %v, want 含 git_ref=abc123", traj.Items[0].EvidenceDelta)
	}

	// 默认分页参数。
	rig.ok("fsm_get_trajectory", map[string]any{"task_id": id}, &traj)
	if traj.Limit != 20 || traj.Offset != 0 || traj.Order != "asc" || len(traj.Items) != 2 {
		t.Errorf("默认分页 = %+v", traj)
	}

	for _, args := range []map[string]any{
		{"task_id": id, "limit": 0},
		{"task_id": id, "limit": 201},
		{"task_id": id, "offset": -1},
	} {
		rig.fails("INVALID_ARGUMENT", "fsm_get_trajectory", args)
	}
	rig.fails("TASK_NOT_FOUND", "fsm_get_trajectory", map[string]any{"task_id": "t-nope"})
	rig.fails("INVALID_ARGUMENT", "fsm_get_trajectory", map[string]any{"task_id": ""})
}

func TestListTasks(t *testing.T) {
	rig := newRig(t)
	a := rig.createTask("shop", "wt-a")
	b := rig.createTask("blog", "wt-b")
	c := rig.createTask("shop", "wt-c")
	rig.fire(c, "START_DESIGN", "开始") // c 最近更新

	var got listResult
	rig.ok("fsm_list_tasks", map[string]any{}, &got)
	if got.Count != 3 || !slices.Equal(taskIDs(got.Tasks), []string{c, b, a}) {
		t.Errorf("看板 = %v (count %d), want 最近更新优先 [%s %s %s]", taskIDs(got.Tasks), got.Count, c, b, a)
	}
	first := got.Tasks[0]
	if first.Project != "shop" || first.Worktree != "wt-c" || first.WorktreePath != "/repo/wt-c" ||
		first.State != "DESIGNING" || first.UpdatedAt == "" || first.Metadata["title"] != "任务 wt-c" {
		t.Errorf("看板项 = %+v", first)
	}

	tests := []struct {
		name string
		args map[string]any
		want []string
	}{
		{"按 project", map[string]any{"project": "shop"}, []string{c, a}},
		{"按 worktree", map[string]any{"worktree": "wt-b"}, []string{b}},
		{"按 state", map[string]any{"state": "DESIGNING"}, []string{c}},
		{"active_only", map[string]any{"active_only": true}, []string{c, b, a}},
		{"limit", map[string]any{"limit": 1}, []string{c}},
		{"无匹配", map[string]any{"project": "none"}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig.ok("fsm_list_tasks", tt.args, &got)
			if !slices.Equal(taskIDs(got.Tasks), tt.want) || got.Count != len(tt.want) {
				t.Errorf("看板 = %v (count %d), want %v", taskIDs(got.Tasks), got.Count, tt.want)
			}
		})
	}

	// 完结的任务从 active_only 里消失。
	rig.drive(a, "DONE")
	rig.ok("fsm_list_tasks", map[string]any{"active_only": true}, &got)
	if !slices.Equal(taskIDs(got.Tasks), []string{c, b}) {
		t.Errorf("active_only 看板 = %v, want [%s %s]", taskIDs(got.Tasks), c, b)
	}
	rig.ok("fsm_list_tasks", map[string]any{"state": "DONE"}, &got)
	if !slices.Equal(taskIDs(got.Tasks), []string{a}) {
		t.Errorf("state=DONE 看板 = %v, want [%s]", taskIDs(got.Tasks), a)
	}

	// 看板项是精简字段：不含 guards 与 evidence。
	var raw struct {
		Tasks []map[string]any `json:"tasks"`
	}
	rig.ok("fsm_list_tasks", map[string]any{"limit": 1}, &raw)
	if keys := sortedKeys(raw.Tasks[0]); !slices.Equal(keys, []string{"metadata", "project", "state", "task_id", "updated_at", "worktree", "worktree_path"}) {
		t.Errorf("看板项字段 = %v", keys)
	}

	rig.fails("INVALID_ARGUMENT", "fsm_list_tasks", map[string]any{"limit": 0})
	rig.fails("INVALID_ARGUMENT", "fsm_list_tasks", map[string]any{"limit": 501})
}

// 入参先按 inputSchema 校验（禁止额外属性、类型、必填、枚举取值），不合法的请求到不了业务逻辑。
func TestSchemaValidationRejectsBadArguments(t *testing.T) {
	rig := newRig(t)
	id := rig.createTask("shop", "wt")
	tests := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"未知参数", "fsm_get_state", map[string]any{"task_id": "x", "foo": 1}},
		{"类型错误", "fsm_list_tasks", map[string]any{"limit": "abc"}},
		{"缺少必填 summary", "fsm_transition", map[string]any{"task_id": "x", "event": "START_DESIGN"}},
		{"缺少必填锚点", "fsm_create", map[string]any{"project": "shop"}},
		{"evidence 不是对象", "fsm_create", map[string]any{"project": "shop", "worktree": "wt", "worktree_path": "/p", "evidence": "x"}},
		// 枚举取值精确匹配：拼错或大小写不符都在 enum 之外。
		{"event 不在 enum 内", "fsm_transition", map[string]any{"task_id": "x", "event": "DEPLOY", "summary": "x"}},
		{"event 大小写不符", "fsm_transition", map[string]any{"task_id": "x", "event": "start_design", "summary": "x"}},
		{"actor 不在 enum 内", "fsm_transition", map[string]any{"task_id": "x", "event": "ABORT_TASK", "summary": "x", "actor": "bot"}},
		{"target_state 不在 enum 内", "fsm_transition", map[string]any{"task_id": "x", "event": "HUMAN_RESUME", "summary": "x", "target_state": "DONE"}},
		{"order 不在 enum 内", "fsm_get_trajectory", map[string]any{"task_id": "x", "order": "sideways"}},
		{"order 大小写不符", "fsm_get_trajectory", map[string]any{"task_id": "x", "order": "ASC"}},
		{"state 不在 enum 内", "fsm_list_tasks", map[string]any{"state": "FINISHED"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := rig.call(tt.tool, tt.args, nil)
			if err == nil || !strings.Contains(err.Error(), `validating "arguments"`) {
				t.Errorf("%s %v 未被入参校验拒绝: %v", tt.tool, tt.args, err)
			}
		})
	}

	// 被拒绝的请求没有任何副作用：既有任务原样，也没有多出任务或轨迹。
	var got stateView
	rig.ok("fsm_get_state", map[string]any{"task_id": id}, &got)
	assertView(t, got, "CREATED", "DISPATCH_BOT", "designer")
	var traj trajectoryResult
	rig.ok("fsm_get_trajectory", map[string]any{"task_id": id}, &traj)
	if traj.Total != 0 {
		t.Errorf("被拒绝的迁移写了脏轨迹: total = %d", traj.Total)
	}
	var list listResult
	rig.ok("fsm_list_tasks", nil, &list)
	if list.Count != 1 {
		t.Errorf("被拒绝的创建仍落了库: count = %d, want 1", list.Count)
	}
}

// enum 之外的取值在入参校验阶段即被拒绝：错误文本指出字段、收到的值与全部合法取值，leader 不必查文档即可改正。
func TestEnumViolationMessage(t *testing.T) {
	rig := newRig(t)
	err := rig.call("fsm_transition", map[string]any{"task_id": "t-x", "event": "DEPLOY", "summary": "x"}, nil)
	if err == nil {
		t.Fatal("event=DEPLOY 未被拒绝")
	}
	for _, want := range []string{"/properties/event", "DEPLOY", "START_DESIGN", "ABORT_TASK"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误文本缺少 %q: %v", want, err)
		}
	}
}

// 验收场景：max_* 经工具传入后按统一边界生效——N 表示最多允许自动重试 / 打回 N 次，0 表示首次即熔断。
func TestRetryLimitsConfiguredThroughTools(t *testing.T) {
	rig := newRig(t)
	create := func(worktree string, limits map[string]any) string {
		args := map[string]any{"project": "shop", "worktree": worktree, "worktree_path": "/repo/" + worktree}
		for k, v := range limits {
			args[k] = v
		}
		var created stateView
		rig.ok("fsm_create", args, &created)
		return created.TaskID
	}

	// 0：不给自动重试 / 打回的机会，首次触发即熔断，计数保持为 0。
	strict := create("wt-strict", map[string]any{"max_code_retries": 0, "max_review_bounces": 0})
	rig.drive(strict, "CODING")
	got := rig.fire(strict, "CODE_FAILED", "编译失败")
	assertView(t, got.stateView, "BLOCKED", "WAIT_USER", "")
	if got.Guards.CodeRetries != 0 || got.Guards.BlockReason == nil || *got.Guards.BlockReason != "[CODE_RETRY_EXCEEDED] 编译失败" {
		t.Errorf("max_code_retries=0 时首次 CODE_FAILED 后 = %+v", got.Guards)
	}

	strictReview := create("wt-strict-review", map[string]any{"max_review_bounces": 0})
	rig.drive(strictReview, "REVIEWING")
	got = rig.fire(strictReview, "REVIEW_REJECTED", "边界未处理")
	assertView(t, got.stateView, "BLOCKED", "WAIT_USER", "")
	if got.Guards.ReviewBounces != 0 || got.Guards.BlockReason == nil || *got.Guards.BlockReason != "[REVIEW_BOUNCE_LIMIT] 边界未处理" {
		t.Errorf("max_review_bounces=0 时首次 REVIEW_REJECTED 后 = %+v", got.Guards)
	}

	// 2：前 2 次失败各放行一次重试，第 3 次熔断，熔断的那一次不计数。
	lenient := create("wt-two", map[string]any{"max_code_retries": 2})
	rig.drive(lenient, "CODING")
	for i := 1; i <= 2; i++ {
		got = rig.fire(lenient, "CODE_FAILED", "编译失败")
		assertView(t, got.stateView, "CODING", "DISPATCH_BOT", "coder")
		if got.Guards.CodeRetries != i {
			t.Fatalf("第 %d 次 CODE_FAILED 后 code_retries = %d, want %d", i, got.Guards.CodeRetries, i)
		}
	}
	got = rig.fire(lenient, "CODE_FAILED", "编译失败")
	assertView(t, got.stateView, "BLOCKED", "WAIT_USER", "")
	if got.Guards.CodeRetries != 2 || got.Guards.BlockReason == nil || *got.Guards.BlockReason != "[CODE_RETRY_EXCEEDED] 编译失败" {
		t.Errorf("max_code_retries=2 时第 3 次 CODE_FAILED 后 = %+v", got.Guards)
	}

	// 阈值不能为负。
	rig.fails("INVALID_ARGUMENT", "fsm_create", map[string]any{
		"project": "shop", "worktree": "wt-neg", "worktree_path": "/repo/wt-neg", "max_code_retries": -1,
	})
}

// 验收场景：按 (project, worktree) 查询时优先返回活跃任务；没有活跃任务才返回最近更新的终态任务。
func TestGetStatePrefersActiveTaskByWorktree(t *testing.T) {
	rig := newRig(t)
	lookup := map[string]any{"project": "shop", "worktree": "feature/login"}

	// 该 worktree 上先跑完一个任务。
	done := rig.createTask("shop", "feature/login")
	rig.drive(done, "DONE")
	var got stateView
	rig.ok("fsm_get_state", lookup, &got)
	assertView(t, got, "DONE", "DONE", "")
	if got.TaskID != done {
		t.Errorf("只有终态任务时读到 %s, want %s", got.TaskID, done)
	}

	// 同一 (project, worktree) 再新建一个活跃任务：返回的是它，而不是旧的 DONE 任务。
	active := rig.createTask("shop", "feature/login")
	rig.ok("fsm_get_state", lookup, &got)
	assertView(t, got, "CREATED", "DISPATCH_BOT", "designer")
	if got.TaskID != active {
		t.Fatalf("存在活跃任务时读到 %s, want 活跃任务 %s", got.TaskID, active)
	}
	rig.fire(active, "START_DESIGN", "开始")
	rig.ok("fsm_get_state", lookup, &got)
	assertView(t, got, "DESIGNING", "DISPATCH_BOT", "designer")
	if got.TaskID != active {
		t.Errorf("活跃任务推进后读到 %s, want %s", got.TaskID, active)
	}

	// 活跃任务也完结后：没有活跃任务，返回最近更新的那一条终态任务。
	rig.fire(active, "ABORT_TASK", "放弃")
	rig.ok("fsm_get_state", lookup, &got)
	assertView(t, got, "ABORTED", "DONE", "")
	if got.TaskID != active {
		t.Errorf("两条终态任务时读到 %s, want 最近更新的 %s", got.TaskID, active)
	}

	// 按 task_id 仍然精确定位，不受优先级影响。
	rig.ok("fsm_get_state", map[string]any{"task_id": done}, &got)
	if got.TaskID != done || got.State != "DONE" {
		t.Errorf("按 task_id 读到 (%s, %s), want (%s, DONE)", got.TaskID, got.State, done)
	}
}

func TestActorsAndSummaryTruncation(t *testing.T) {
	rig := newRig(t)
	id := rig.createTask("shop", "wt")

	// 超过 500 字符的摘要按字符截断，不产生半个字符。
	rig.ok("fsm_transition", map[string]any{
		"task_id": id, "event": "START_DESIGN", "summary": strings.Repeat("长", 600), "actor": "designer",
	}, nil)
	// actor 缺省为 leader。
	rig.ok("fsm_transition", map[string]any{"task_id": id, "event": "SPEC_READY", "summary": "设计完成"}, nil)

	var traj trajectoryResult
	rig.ok("fsm_get_trajectory", map[string]any{"task_id": id}, &traj)
	if len(traj.Items) != 2 || traj.Items[0].Actor != "designer" || traj.Items[1].Actor != "leader" {
		t.Fatalf("轨迹 = %+v", traj.Items)
	}
	if got := traj.Items[0].Summary; got != strings.Repeat("长", 500) {
		t.Errorf("摘要长度 = %d 字符, want 500", len([]rune(got)))
	}
}

// 非领域错误（如数据库已关闭）以 INTERNAL 报告，而不是让协议层崩溃。
func TestInternalErrorIsReportedAsINTERNAL(t *testing.T) {
	rig := newRig(t)
	id := rig.createTask("shop", "wt")
	if err := rig.store.Close(); err != nil {
		t.Fatal(err)
	}
	msg := rig.fails("INTERNAL", "fsm_get_state", map[string]any{"task_id": id})
	if !strings.Contains(msg, "服务内部错误") {
		t.Errorf("错误文本 = %s", msg)
	}
}
