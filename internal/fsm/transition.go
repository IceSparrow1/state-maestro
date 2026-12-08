package fsm

import (
	"slices"
	"strings"
)

// 守卫熔断原因前缀：block_reason = 前缀 + 迁移摘要。
const (
	prefixCodeStalled       = "[CODE_STALLED] "
	prefixCodeRetryExceeded = "[CODE_RETRY_EXCEEDED] "
	prefixReviewStalled     = "[REVIEW_STALLED_SAME_ISSUE] "
	prefixReviewBounceLimit = "[REVIEW_BOUNCE_LIMIT] "
)

// Step 是一次迁移尝试的全部输入。
type Step struct {
	// Event 是触发迁移的事件。
	Event Event
	// Summary 是本次跃迁的结果摘要；服务端去首尾空白并截断到 MaxSummaryRunes。
	Summary string
	// IsSameIssue 表示 leader 判定本次失败/打回与上一轮是同一问题，仅 CODE_FAILED / REVIEW_REJECTED 有效。
	IsSameIssue bool
	// TargetState 是 HUMAN_RESUME 的恢复目标，仅该事件有效。
	TargetState State
}

// Result 是一次合法迁移的输出。
type Result struct {
	// From / To 是迁移前后状态；守卫允许原地自迁移（如 CODE_FAILED 后仍在 CODING）。
	From State
	To   State
	// Guards 是迁移后的守卫快照。
	Guards Guards
	// Summary 是规范化后的摘要，供轨迹落库。
	Summary string
}

// ruleKey 定位一条「状态 + 事件」规则。
type ruleKey struct {
	state State
	event Event
}

// rule.next 计算目标状态，守卫副作用直接写入 g。
type rule struct {
	next func(step Step, g *Guards) State
}

// rules 是状态机规范的固定规则（规则 1–14）；HUMAN_RESUME 仅在 BLOCKED 下登记。
var rules = map[ruleKey]rule{
	{StateCreated, EventStartDesign}: to(StateDesigning),

	{StateDesigning, EventSpecReady}:         to(StateWaitSpecApproval),
	{StateDesigning, EventNeedClarification}: block(""),

	{StateWaitSpecApproval, EventSpecApproved}: to(StateCoding),
	{StateWaitSpecApproval, EventSpecRejected}: to(StateDesigning),

	{StateCoding, EventCodeSubmitted}: via(StateReviewing, func(g *Guards) { g.LastCodeError = nil }),
	{StateCoding, EventCodeFailed}:    rule{next: onCodeFailed},
	{StateCoding, EventSpecDefect}:    block(""),

	{StateReviewing, EventReviewApproved}: via(StateWaitFinalApproval, func(g *Guards) { g.LastReviewRejection = nil }),
	{StateReviewing, EventReviewRejected}: rule{next: onReviewRejected},

	{StateWaitFinalApproval, EventFinalApproved}:         to(StateDone),
	{StateWaitFinalApproval, EventFinalRejectedToCode}:   via(StateCoding, resetCounters),
	{StateWaitFinalApproval, EventFinalRejectedToDesign}: via(StateDesigning, resetCounters),

	{StateBlocked, EventHumanResume}: rule{next: onHumanResume},
}

// anyStateRules 适用于任意非终态（规则 15、16）。
var anyStateRules = map[Event]rule{
	EventProtocolError: block(""),
	EventAbortTask:     to(StateAborted),
}

// lookup 返回 (state, event) 对应的规则；终态不接受任何事件。
func lookup(state State, event Event) (rule, bool) {
	if r, ok := rules[ruleKey{state, event}]; ok {
		return r, true
	}
	if r, ok := anyStateRules[event]; ok && !IsTerminal(state) {
		return r, true
	}
	return rule{}, false
}

// AllowedEvents 按规范顺序列出状态 s 下合法的事件；终态返回 nil。
func AllowedEvents(s State) []Event {
	var out []Event
	for _, e := range Events {
		if _, ok := rules[ruleKey{s, e}]; ok {
			out = append(out, e)
		}
	}
	if !IsTerminal(s) {
		out = append(out, EventProtocolError, EventAbortTask)
	}
	return out
}

// Apply 计算一次迁移：合法则返回新状态与新守卫（入参不被修改），非法则返回错误且无任何副作用。
func Apply(state State, guards Guards, step Step) (Result, error) {
	if !ValidState(state) {
		return Result{}, NewError(CodeInvalidArgument, "未知状态 %q", state)
	}
	if !ValidEvent(step.Event) {
		return Result{}, NewError(CodeUnknownEvent, "未知事件 %q", step.Event)
	}
	r, ok := lookup(state, step.Event)
	if !ok {
		if IsTerminal(state) {
			return Result{}, NewError(CodeIllegalTransition, "状态 %s 是终态，不接受事件 %s", state, step.Event)
		}
		return Result{}, NewError(CodeIllegalTransition,
			"状态 %s 不接受事件 %s，状态未变更；可用事件: %s", state, step.Event, quoteEvents(AllowedEvents(state)))
	}

	summary, err := normalizeSummary(step.Summary)
	if err != nil {
		return Result{}, err
	}
	step.Summary = summary
	if err := validateParams(step); err != nil {
		return Result{}, err
	}

	g := guards
	to := r.next(step, &g)
	return Result{From: state, To: to, Guards: g, Summary: summary}, nil
}

// validateParams 拒绝与事件不匹配的参数，避免 leader 传错却「静默成功」。
func validateParams(step Step) error {
	if step.Event == EventHumanResume {
		if slices.Contains(ResumeTargets, step.TargetState) {
			return nil
		}
		return NewError(CodeInvalidArgument,
			"HUMAN_RESUME 必须通过 target_state 指定恢复目标，且只能是 DESIGNING / CODING / REVIEWING 之一（收到 %q）",
			step.TargetState)
	}
	if step.TargetState != "" {
		return NewError(CodeInvalidArgument, "target_state 仅在 HUMAN_RESUME 时有效（事件 %s 不接受）", step.Event)
	}
	if step.IsSameIssue && step.Event != EventCodeFailed && step.Event != EventReviewRejected {
		return NewError(CodeInvalidArgument, "is_same_issue 仅在 CODE_FAILED / REVIEW_REJECTED 时有效（事件 %s 不接受）", step.Event)
	}
	return nil
}

func normalizeSummary(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", NewError(CodeInvalidArgument, "summary 不能为空")
	}
	if r := []rune(s); len(r) > MaxSummaryRunes {
		return string(r[:MaxSummaryRunes]), nil
	}
	return s, nil
}

// onCodeFailed 与 onReviewRejected 的阈值边界一致（见 Guards）：计数未达 max_* 才放行并计数，否则熔断。
// is_same_issue 先于阈值判断：同一问题反复出现，说明继续重试已无意义。
func onCodeFailed(step Step, g *Guards) State {
	switch {
	case step.IsSameIssue:
		return blockNow(g, prefixCodeStalled, step.Summary)
	case g.CodeRetries >= g.MaxCodeRetries:
		return blockNow(g, prefixCodeRetryExceeded, step.Summary)
	}
	g.CodeRetries++
	g.LastCodeError = ptr(step.Summary)
	return StateCoding
}

func onReviewRejected(step Step, g *Guards) State {
	switch {
	case step.IsSameIssue:
		return blockNow(g, prefixReviewStalled, step.Summary)
	case g.ReviewBounces >= g.MaxReviewBounces:
		return blockNow(g, prefixReviewBounceLimit, step.Summary)
	}
	g.ReviewBounces++
	g.CodeRetries = 0
	g.LastReviewRejection = ptr(step.Summary)
	return StateCoding
}

func onHumanResume(step Step, g *Guards) State {
	g.CodeRetries = 0
	g.BlockReason, g.LastCodeError, g.LastReviewRejection = nil, nil, nil
	return step.TargetState
}

func to(target State) rule {
	return rule{next: func(_ Step, _ *Guards) State { return target }}
}

// via 迁移到 target 并执行守卫副作用。
func via(target State, effect func(*Guards)) rule {
	return rule{next: func(_ Step, g *Guards) State {
		effect(g)
		return target
	}}
}

// block 熔断；prefix 为空表示主动转阻塞（NEED_CLARIFICATION / SPEC_DEFECT / PROTOCOL_ERROR）。
func block(prefix string) rule {
	return rule{next: func(step Step, g *Guards) State { return blockNow(g, prefix, step.Summary) }}
}

func blockNow(g *Guards, prefix, summary string) State {
	g.BlockReason = ptr(prefix + summary)
	return StateBlocked
}

func resetCounters(g *Guards) {
	g.CodeRetries, g.ReviewBounces = 0, 0
	g.LastCodeError, g.LastReviewRejection = nil, nil
}

func ptr(s string) *string { return &s }
