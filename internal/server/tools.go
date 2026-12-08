package server

import (
	"context"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"state-maestro/internal/fsm"
	"state-maestro/internal/store"
)

// CodeInternal 表示非领域错误（如数据库故障）：请求未生效，原因附在错误文本里。
const CodeInternal = "INTERNAL"

// stateView 是任务快照的对外形态：fsm_create、fsm_get_state 返回它，fsm_transition 在它之上附带本次迁移的信息。
type stateView struct {
	// 业务锚点层。
	TaskID       string `json:"task_id" jsonschema:"任务 ID"`
	Project      string `json:"project" jsonschema:"项目名"`
	Worktree     string `json:"worktree" jsonschema:"分支 / worktree 标识"`
	WorktreePath string `json:"worktree_path" jsonschema:"该 worktree 的目录路径"`

	// FSM 核心层。
	State  string     `json:"state" jsonschema:"当前状态"`
	Guards fsm.Guards `json:"guards"`

	// Agent 扩展层。
	Evidence map[string]any `json:"evidence" jsonschema:"证据引用，如 spec_files、git_ref、review_file、human_note"`
	Metadata map[string]any `json:"metadata" jsonschema:"Agent 自定义的描述信息，如 title、summary、priority"`

	// 给 leader 的下一步指引。
	Action      fsm.Action `json:"action" jsonschema:"下一步动作：DISPATCH_BOT（派发 next_bot）| WAIT_USER（等待人工）| DONE"`
	NextBot     *string    `json:"next_bot" jsonschema:"下一个应派发的 Bot；无需派发时为 null"`
	Instruction string     `json:"instruction" jsonschema:"给 leader 的下一步指引"`

	CreatedAt string `json:"created_at" jsonschema:"创建时间（ISO-8601 UTC）"`
	UpdatedAt string `json:"updated_at" jsonschema:"最近更新时间（ISO-8601 UTC）"`
}

type transitionView struct {
	stateView
	FromState string `json:"from_state" jsonschema:"迁移前状态"`
	Event     string `json:"event" jsonschema:"本次提交的事件"`
	Seq       int    `json:"seq" jsonschema:"本次迁移在轨迹中的序号"`
}

type trajectoryItem struct {
	Seq           int    `json:"seq"`
	FromState     string `json:"from_state"`
	Event         string `json:"event"`
	ToState       string `json:"to_state"`
	Actor         string `json:"actor"`
	Summary       string `json:"summary"`
	EvidenceDelta any    `json:"evidence_delta" jsonschema:"本次提交的 evidence 增量；未提交时为 null"`
	CreatedAt     string `json:"created_at"`
}

type trajectoryResult struct {
	TaskID string           `json:"task_id"`
	Total  int              `json:"total" jsonschema:"该任务的轨迹总数"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
	Order  string           `json:"order"`
	Items  []trajectoryItem `json:"items"`
}

type taskBrief struct {
	TaskID       string `json:"task_id"`
	Project      string `json:"project"`
	Worktree     string `json:"worktree"`
	WorktreePath string `json:"worktree_path"`
	State        string `json:"state"`
	UpdatedAt    string `json:"updated_at"`
	// Metadata 是 metadata 的摘要：只保留顶层标量，长字符串截断到 200 字符。
	Metadata map[string]any `json:"metadata"`
}

type listResult struct {
	Tasks []taskBrief `json:"tasks"`
	Count int         `json:"count" jsonschema:"本页返回的任务数"`
}

const (
	defaultTrajectoryLimit = 20
	defaultListLimit       = 50
)

// sortOrders 是 fsm_get_trajectory 的 order 取值，同时作为该入参的 enum。
var sortOrders = []string{"asc", "desc"}

// --- fsm_create ---

type createArgs struct {
	Project      string         `json:"project" jsonschema:"项目名"`
	Worktree     string         `json:"worktree" jsonschema:"分支 / worktree 标识"`
	WorktreePath string         `json:"worktree_path" jsonschema:"该 worktree 的目录路径"`
	TaskID       string         `json:"task_id,omitempty" jsonschema:"可选。自定义任务 ID；不传则由服务端生成"`
	Evidence     map[string]any `json:"evidence,omitempty" jsonschema:"可选。初始证据引用，如 spec_files、git_ref"`
	Metadata     map[string]any `json:"metadata,omitempty" jsonschema:"可选。自定义描述信息，如 title、summary、priority"`
	// MaxCodeRetries / MaxReviewBounces 用指针区分「未传」与显式传 0。
	MaxCodeRetries   *int `json:"max_code_retries,omitempty" jsonschema:"可选。最多允许自动重试的次数：CODE_FAILED 时若 code_retries 已达到该值则熔断进入 BLOCKED，默认 3；0 表示首次失败即熔断"`
	MaxReviewBounces *int `json:"max_review_bounces,omitempty" jsonschema:"可选。最多允许审查打回的次数：REVIEW_REJECTED 时若 review_bounces 已达到该值则熔断进入 BLOCKED，默认 3；0 表示首次打回即熔断"`
}

func (s *Server) create(ctx context.Context, _ *mcp.CallToolRequest, in createArgs) (*mcp.CallToolResult, stateView, error) {
	task, err := s.store.Create(ctx, store.CreateInput{
		Project:          in.Project,
		Worktree:         in.Worktree,
		WorktreePath:     in.WorktreePath,
		TaskID:           in.TaskID,
		Evidence:         in.Evidence,
		Metadata:         in.Metadata,
		MaxCodeRetries:   in.MaxCodeRetries,
		MaxReviewBounces: in.MaxReviewBounces,
	})
	if err != nil {
		return nil, stateView{}, toolError(err)
	}
	return nil, newStateView(task), nil
}

// --- fsm_get_state ---

type getStateArgs struct {
	TaskID   string `json:"task_id,omitempty" jsonschema:"任务 ID（与 project + worktree 二选一）"`
	Project  string `json:"project,omitempty" jsonschema:"项目名；与 worktree 一起定位该 worktree 下的任务"`
	Worktree string `json:"worktree,omitempty" jsonschema:"分支 / worktree 标识"`
}

func (s *Server) getState(ctx context.Context, _ *mcp.CallToolRequest, in getStateArgs) (*mcp.CallToolResult, stateView, error) {
	var (
		task *store.Task
		err  error
	)
	switch taskID, project, worktree := strings.TrimSpace(in.TaskID), strings.TrimSpace(in.Project), strings.TrimSpace(in.Worktree); {
	case taskID != "":
		task, err = s.store.Get(ctx, taskID)
	case project != "" && worktree != "":
		task, err = s.store.GetByWorktree(ctx, project, worktree)
	default:
		return nil, stateView{}, fsm.NewError(fsm.CodeInvalidArgument,
			"需要 task_id，或 project + worktree 二选一（project 与 worktree 必须同时提供）")
	}
	if err != nil {
		return nil, stateView{}, toolError(err)
	}
	return nil, newStateView(task), nil
}

// --- fsm_transition ---

type transitionArgs struct {
	TaskID string `json:"task_id" jsonschema:"任务 ID"`
	// 枚举型入参（event / actor / target_state）的合法取值见 inputSchema 的 enum。
	Event   fsm.Event `json:"event" jsonschema:"事件名，取值见 enum"`
	Summary string    `json:"summary" jsonschema:"本次跃迁的结果摘要（必填，服务端截断到 500 字符）"`
	Actor   fsm.Actor `json:"actor,omitempty" jsonschema:"可选。触发者，取值见 enum，默认 leader"`
	// IsSameIssue 用指针区分「未传」与显式 false；两者行为相同。
	IsSameIssue   *bool          `json:"is_same_issue,omitempty" jsonschema:"可选。leader 判定本次失败/打回与上一轮是同一问题；仅 CODE_FAILED / REVIEW_REJECTED 有效，默认 false"`
	TargetState   fsm.State      `json:"target_state,omitempty" jsonschema:"仅 HUMAN_RESUME 时必填：恢复到的目标状态，取值见 enum"`
	EvidencePatch map[string]any `json:"evidence_patch,omitempty" jsonschema:"可选。增量合并到 evidence：顶层键覆盖，值为 null 表示删除该键"`
	MetadataPatch map[string]any `json:"metadata_patch,omitempty" jsonschema:"可选。增量合并到 metadata，语义同 evidence_patch"`
}

func (s *Server) transition(ctx context.Context, _ *mcp.CallToolRequest, in transitionArgs) (*mcp.CallToolResult, transitionView, error) {
	taskID, err := requireTaskID(in.TaskID)
	if err != nil {
		return nil, transitionView{}, err
	}
	sameIssue := in.IsSameIssue != nil && *in.IsSameIssue
	task, rec, err := s.store.Transition(ctx, taskID, store.TransitionInput{
		Step: fsm.Step{
			Event:       in.Event,
			Summary:     in.Summary,
			IsSameIssue: sameIssue,
			TargetState: in.TargetState,
		},
		Actor:         in.Actor,
		EvidencePatch: in.EvidencePatch,
		MetadataPatch: in.MetadataPatch,
	})
	if err != nil {
		return nil, transitionView{}, toolError(err)
	}
	return nil, transitionView{
		stateView: newStateView(task),
		FromState: string(rec.FromState),
		Event:     string(rec.Event),
		Seq:       rec.Seq,
	}, nil
}

// --- fsm_get_trajectory ---

type trajectoryArgs struct {
	TaskID string `json:"task_id" jsonschema:"任务 ID"`
	Limit  *int   `json:"limit,omitempty" jsonschema:"可选。每页条数，1–200，默认 20"`
	Offset int    `json:"offset,omitempty" jsonschema:"可选。偏移量，作用于排序后的结果集，默认 0"`
	Order  string `json:"order,omitempty" jsonschema:"可选。asc（从早到晚）| desc（最新在前），默认 asc；取值见 enum"`
}

func (s *Server) getTrajectory(ctx context.Context, _ *mcp.CallToolRequest, in trajectoryArgs) (*mcp.CallToolResult, trajectoryResult, error) {
	taskID, err := requireTaskID(in.TaskID)
	if err != nil {
		return nil, trajectoryResult{}, err
	}
	// order 的合法取值由 inputSchema 的 enum 把关，能到这里的一定是 sortOrders 之一。
	limit, order := defaultTrajectoryLimit, sortOrders[0]
	if in.Limit != nil {
		limit = *in.Limit
	}
	if in.Order != "" {
		order = in.Order
	}

	traj, err := s.store.Trajectory(ctx, taskID, store.Page{Limit: limit, Offset: in.Offset, Desc: order == "desc"})
	if err != nil {
		return nil, trajectoryResult{}, toolError(err)
	}
	out := trajectoryResult{TaskID: taskID, Total: traj.Total, Limit: limit, Offset: in.Offset, Order: order, Items: make([]trajectoryItem, len(traj.Items))}
	for i, it := range traj.Items {
		out.Items[i] = trajectoryItem{
			Seq:           it.Seq,
			FromState:     string(it.FromState),
			Event:         string(it.Event),
			ToState:       string(it.ToState),
			Actor:         string(it.Actor),
			Summary:       it.Summary,
			EvidenceDelta: it.EvidenceDelta,
			CreatedAt:     it.CreatedAt,
		}
	}
	return nil, out, nil
}

// --- fsm_list_tasks ---

type listArgs struct {
	Project    string `json:"project,omitempty" jsonschema:"可选。按项目过滤"`
	Worktree   string `json:"worktree,omitempty" jsonschema:"可选。按 worktree 过滤"`
	State      string `json:"state,omitempty" jsonschema:"可选。按状态过滤，取值见 enum"`
	ActiveOnly bool   `json:"active_only,omitempty" jsonschema:"可选。只看未完结（非 DONE / ABORTED）的任务，默认 false"`
	Limit      *int   `json:"limit,omitempty" jsonschema:"可选。返回条数，1–500，默认 50"`
}

func (s *Server) listTasks(ctx context.Context, _ *mcp.CallToolRequest, in listArgs) (*mcp.CallToolResult, listResult, error) {
	limit := defaultListLimit
	if in.Limit != nil {
		limit = *in.Limit
	}
	items, err := s.store.List(ctx, store.Filter{
		Project:    in.Project,
		Worktree:   in.Worktree,
		State:      fsm.State(in.State),
		ActiveOnly: in.ActiveOnly,
		Limit:      limit,
	})
	if err != nil {
		return nil, listResult{}, toolError(err)
	}
	out := listResult{Tasks: make([]taskBrief, len(items)), Count: len(items)}
	for i, it := range items {
		out.Tasks[i] = taskBrief{
			TaskID:       it.TaskID,
			Project:      it.Project,
			Worktree:     it.Worktree,
			WorktreePath: it.WorktreePath,
			State:        string(it.State),
			UpdatedAt:    it.UpdatedAt,
			Metadata:     it.Metadata,
		}
	}
	return nil, out, nil
}

// newStateView 把任务快照与状态视图拼成对外形态。
func newStateView(t *store.Task) stateView {
	v := fsm.ViewOf(t.State)
	return stateView{
		TaskID:       t.TaskID,
		Project:      t.Project,
		Worktree:     t.Worktree,
		WorktreePath: t.WorktreePath,
		State:        string(t.State),
		Guards:       t.Guards,
		Evidence:     t.Evidence,
		Metadata:     t.Metadata,
		Action:       v.Action,
		NextBot:      v.NextBot,
		Instruction:  v.Instruction,
		CreatedAt:    t.CreatedAt,
		UpdatedAt:    t.UpdatedAt,
	}
}

func requireTaskID(taskID string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return "", fsm.NewError(fsm.CodeInvalidArgument, "task_id 不能为空")
	}
	return taskID, nil
}

// toolError 把领域错误原样透出（文本自带 [CODE] 前缀），其余错误归为 INTERNAL 并保留原因。
func toolError(err error) error {
	var e *fsm.Error
	if errors.As(err, &e) {
		return err
	}
	return fsm.NewError(CodeInternal, "服务内部错误: %v", err)
}
