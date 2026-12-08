// Package fsm 是 StateMaestro 的领域核心：状态、事件与守卫规则的纯函数实现。
//
// 本包不做任何 IO，也不依赖存储层；一次迁移的结果只由 (state, guards, step) 决定。
package fsm

import "slices"

// State 是任务当前所处的状态。
type State string

const (
	StateCreated           State = "CREATED"
	StateDesigning         State = "DESIGNING"
	StateWaitSpecApproval  State = "WAIT_SPEC_APPROVAL"
	StateCoding            State = "CODING"
	StateReviewing         State = "REVIEWING"
	StateWaitFinalApproval State = "WAIT_FINAL_APPROVAL"
	StateBlocked           State = "BLOCKED"
	StateDone              State = "DONE"
	StateAborted           State = "ABORTED"
)

// States 是全部状态，顺序与状态机规范一致；对外枚举（如工具 schema 的 enum）沿用该顺序。
var States = []State{
	StateCreated,
	StateDesigning,
	StateWaitSpecApproval,
	StateCoding,
	StateReviewing,
	StateWaitFinalApproval,
	StateBlocked,
	StateDone,
	StateAborted,
}

// ValidState 报告 s 是否为已定义的状态。
func ValidState(s State) bool { return slices.Contains(States, s) }

// IsTerminal 报告 s 是否为终态；终态不再接受任何事件。
func IsTerminal(s State) bool { return s == StateDone || s == StateAborted }

// Event 是触发状态迁移的事件。
type Event string

const (
	EventStartDesign           Event = "START_DESIGN"
	EventSpecReady             Event = "SPEC_READY"
	EventNeedClarification     Event = "NEED_CLARIFICATION"
	EventSpecApproved          Event = "SPEC_APPROVED"
	EventSpecRejected          Event = "SPEC_REJECTED"
	EventCodeSubmitted         Event = "CODE_SUBMITTED"
	EventCodeFailed            Event = "CODE_FAILED"
	EventSpecDefect            Event = "SPEC_DEFECT"
	EventReviewApproved        Event = "REVIEW_APPROVED"
	EventReviewRejected        Event = "REVIEW_REJECTED"
	EventFinalApproved         Event = "FINAL_APPROVED"
	EventFinalRejectedToCode   Event = "FINAL_REJECTED_TO_CODE"
	EventFinalRejectedToDesign Event = "FINAL_REJECTED_TO_DESIGN"
	EventHumanResume           Event = "HUMAN_RESUME"
	EventProtocolError         Event = "PROTOCOL_ERROR"
	EventAbortTask             Event = "ABORT_TASK"
)

// Events 是全部事件，顺序与状态机规范一致；对外展示「可用事件」时沿用该顺序。
var Events = []Event{
	EventStartDesign,
	EventSpecReady,
	EventNeedClarification,
	EventSpecApproved,
	EventSpecRejected,
	EventCodeSubmitted,
	EventCodeFailed,
	EventSpecDefect,
	EventReviewApproved,
	EventReviewRejected,
	EventFinalApproved,
	EventFinalRejectedToCode,
	EventFinalRejectedToDesign,
	EventHumanResume,
	EventProtocolError,
	EventAbortTask,
}

// ValidEvent 报告 e 是否为已定义的事件。
func ValidEvent(e Event) bool { return slices.Contains(Events, e) }

// Action 是返回给 leader 的下一步动作。
type Action string

const (
	ActionDispatchBot Action = "DISPATCH_BOT"
	ActionWaitUser    Action = "WAIT_USER"
	ActionDone        Action = "DONE"
)

// Actor 是触发迁移的角色。
type Actor string

const (
	ActorLeader   Actor = "leader"
	ActorDesigner Actor = "designer"
	ActorCoder    Actor = "coder"
	ActorReviewer Actor = "reviewer"
	ActorUser     Actor = "user"
)

// Actors 是全部角色，顺序与状态机规范一致。
var Actors = []Actor{
	ActorLeader,
	ActorDesigner,
	ActorCoder,
	ActorReviewer,
	ActorUser,
}

// ValidActor 报告 a 是否为已定义的角色。
func ValidActor(a Actor) bool { return slices.Contains(Actors, a) }

const (
	// DefaultMaxCodeRetries 是 max_code_retries 的默认值。
	DefaultMaxCodeRetries = 3
	// DefaultMaxReviewBounces 是 max_review_bounces 的默认值。
	DefaultMaxReviewBounces = 3
	// MaxSummaryRunes 是迁移摘要的服务端截断上限（按字符计）。
	MaxSummaryRunes = 500
)

// ResumeTargets 是 HUMAN_RESUME 可以恢复到的目标状态。
var ResumeTargets = []State{StateDesigning, StateCoding, StateReviewing}

// Guards 是服务端强控的防空转守卫，禁止外部直接覆写。
// 两个阈值的边界语义一致：max_* = N 表示最多允许自动重试 / 打回 N 次——
// 触发前计数已达到 N 则熔断进入 BLOCKED，否则计数 +1 并放行；N = 0 时首次触发即熔断。
type Guards struct {
	CodeRetries         int     `json:"code_retries" jsonschema:"已自动重试的开发次数（CODE_FAILED 被放行的次数，上限为 max_code_retries）"`
	MaxCodeRetries      int     `json:"max_code_retries" jsonschema:"最多允许自动重试的次数：CODE_FAILED 时若 code_retries 已达到该值则熔断进入 BLOCKED；0 表示首次失败即熔断"`
	ReviewBounces       int     `json:"review_bounces" jsonschema:"已自动打回重做的次数（REVIEW_REJECTED 被放行的次数，上限为 max_review_bounces）"`
	MaxReviewBounces    int     `json:"max_review_bounces" jsonschema:"最多允许审查打回的次数：REVIEW_REJECTED 时若 review_bounces 已达到该值则熔断进入 BLOCKED；0 表示首次打回即熔断"`
	LastCodeError       *string `json:"last_code_error" jsonschema:"上一次开发失败摘要，供 leader 语义比对；无则为 null"`
	LastReviewRejection *string `json:"last_review_rejection" jsonschema:"上一次审查打回摘要，供 leader 语义比对；无则为 null"`
	BlockReason         *string `json:"block_reason" jsonschema:"进入 BLOCKED 的熔断原因；非 BLOCKED 时为 null"`
}

// NewGuards 返回一个任务的初始守卫。
func NewGuards(maxCodeRetries, maxReviewBounces int) Guards {
	return Guards{MaxCodeRetries: maxCodeRetries, MaxReviewBounces: maxReviewBounces}
}

// View 是状态对外呈现的「下一步该做什么」。
type View struct {
	// Action 是返回给 leader 的动作：DISPATCH_BOT / WAIT_USER / DONE。
	Action Action
	// NextBot 是下一个应派发的 Bot；无需派发时为 nil。
	NextBot *string
	// Instruction 是给 leader 的下一步指引。
	Instruction string
}

var (
	botDesigner = "designer"
	botCoder    = "coder"
	botReviewer = "reviewer"
)

var views = map[State]View{
	StateCreated: {
		Action:  ActionDispatchBot,
		NextBot: &botDesigner,
		Instruction: "派发 designer 开始方案设计：实际派发时由 leader 提交 START_DESIGN；" +
			"设计产出后由 designer 提交 SPEC_READY（需求不明确则提交 NEED_CLARIFICATION）。",
	},
	StateDesigning: {
		Action:  ActionDispatchBot,
		NextBot: &botDesigner,
		Instruction: "designer 设计中：完成后提交 SPEC_READY 进入人工审核；" +
			"需求不明确则提交 NEED_CLARIFICATION，任务将熔断等待人工澄清。",
	},
	StateWaitSpecApproval: {
		Action: ActionWaitUser,
		Instruction: "人工介入点 1，等待用户审核 Spec：通过提交 SPEC_APPROVED 进入开发；" +
			"驳回提交 SPEC_REJECTED 退回设计。",
	},
	StateCoding: {
		Action:  ActionDispatchBot,
		NextBot: &botCoder,
		Instruction: "派发 coder 开发并自测：完成后提交 CODE_SUBMITTED；失败提交 CODE_FAILED" +
			"（与上次同一问题可带 is_same_issue=true）；发现 Spec 缺陷提交 SPEC_DEFECT，任务将熔断。",
	},
	StateReviewing: {
		Action:  ActionDispatchBot,
		NextBot: &botReviewer,
		Instruction: "派发 reviewer 独立审查：通过提交 REVIEW_APPROVED；打回提交 REVIEW_REJECTED" +
			"（与上一轮是同一问题可带 is_same_issue=true）。",
	},
	StateWaitFinalApproval: {
		Action: ActionWaitUser,
		Instruction: "人工介入点 2，Bot Review 已通过，等待用户最终验收：通过提交 FINAL_APPROVED；" +
			"不满意提交 FINAL_REJECTED_TO_CODE 退回开发，或 FINAL_REJECTED_TO_DESIGN 退回设计。",
	},
	StateBlocked: {
		Action: ActionWaitUser,
		Instruction: "任务已熔断，原因见 guards.block_reason：人工排障后提交 HUMAN_RESUME" +
			"（target_state 为 DESIGNING / CODING / REVIEWING 之一）恢复，或提交 ABORT_TASK 中止。",
	},
	StateDone: {
		Action:      ActionDone,
		Instruction: "任务已交付完成，无后续动作。",
	},
	StateAborted: {
		Action:      ActionDone,
		Instruction: "任务已中止，无后续动作。",
	},
}

// ViewOf 返回状态 s 对应的动作与指引。
func ViewOf(s State) View { return views[s] }
