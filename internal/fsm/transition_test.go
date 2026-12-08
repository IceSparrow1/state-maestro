package fsm

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// guardView 是 Guards 的可比较投影：可空字符串还原为文本，nil 记作 "<nil>"。
type guardView struct {
	CodeRetries, MaxCodeRetries        int
	ReviewBounces, MaxReviewBounces    int
	LastCodeError, LastReviewRejection string
	BlockReason                        string
}

func view(g Guards) guardView {
	return guardView{
		CodeRetries:         g.CodeRetries,
		MaxCodeRetries:      g.MaxCodeRetries,
		ReviewBounces:       g.ReviewBounces,
		MaxReviewBounces:    g.MaxReviewBounces,
		LastCodeError:       deref(g.LastCodeError),
		LastReviewRejection: deref(g.LastReviewRejection),
		BlockReason:         deref(g.BlockReason),
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestApplyFixedRules(t *testing.T) {
	const s = "摘要"
	loaded := Guards{
		CodeRetries: 2, MaxCodeRetries: 3,
		ReviewBounces: 2, MaxReviewBounces: 3,
		LastCodeError: ptr("旧错误"), LastReviewRejection: ptr("旧打回"),
	}

	tests := []struct {
		name   string
		state  State
		event  Event
		in     Guards
		wantTo State
		want   Guards
	}{
		{"规则1 START_DESIGN", StateCreated, EventStartDesign,
			NewGuards(3, 3), StateDesigning, NewGuards(3, 3)},
		{"规则2 SPEC_READY", StateDesigning, EventSpecReady,
			NewGuards(3, 3), StateWaitSpecApproval, NewGuards(3, 3)},
		{"规则3 NEED_CLARIFICATION 主动转阻塞", StateDesigning, EventNeedClarification,
			NewGuards(3, 3), StateBlocked, Guards{MaxCodeRetries: 3, MaxReviewBounces: 3, BlockReason: ptr(s)}},
		{"规则4 SPEC_APPROVED", StateWaitSpecApproval, EventSpecApproved,
			NewGuards(3, 3), StateCoding, NewGuards(3, 3)},
		{"规则5 SPEC_REJECTED", StateWaitSpecApproval, EventSpecRejected,
			NewGuards(3, 3), StateDesigning, NewGuards(3, 3)},
		{"规则6 CODE_SUBMITTED 只清空 last_code_error", StateCoding, EventCodeSubmitted,
			loaded, StateReviewing,
			Guards{CodeRetries: 2, MaxCodeRetries: 3, ReviewBounces: 2, MaxReviewBounces: 3, LastReviewRejection: ptr("旧打回")}},
		{"规则8 SPEC_DEFECT 主动转阻塞", StateCoding, EventSpecDefect,
			loaded, StateBlocked,
			Guards{CodeRetries: 2, MaxCodeRetries: 3, ReviewBounces: 2, MaxReviewBounces: 3, LastCodeError: ptr("旧错误"), LastReviewRejection: ptr("旧打回"), BlockReason: ptr(s)}},
		{"规则9 REVIEW_APPROVED 只清空 last_review_rejection", StateReviewing, EventReviewApproved,
			loaded, StateWaitFinalApproval,
			Guards{CodeRetries: 2, MaxCodeRetries: 3, ReviewBounces: 2, MaxReviewBounces: 3, LastCodeError: ptr("旧错误")}},
		{"规则11 FINAL_APPROVED", StateWaitFinalApproval, EventFinalApproved,
			loaded, StateDone,
			Guards{CodeRetries: 2, MaxCodeRetries: 3, ReviewBounces: 2, MaxReviewBounces: 3, LastCodeError: ptr("旧错误"), LastReviewRejection: ptr("旧打回")}},
		{"规则12 FINAL_REJECTED_TO_CODE 重置计数与锚点", StateWaitFinalApproval, EventFinalRejectedToCode,
			loaded, StateCoding, NewGuards(3, 3)},
		{"规则13 FINAL_REJECTED_TO_DESIGN 重置计数与锚点", StateWaitFinalApproval, EventFinalRejectedToDesign,
			loaded, StateDesigning, NewGuards(3, 3)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := view(tt.in)
			got, err := Apply(tt.state, tt.in, Step{Event: tt.event, Summary: "  " + s + "  "})
			if err != nil {
				t.Fatalf("Apply 返回错误: %v", err)
			}
			if got.From != tt.state || got.To != tt.wantTo {
				t.Errorf("迁移 = %s -> %s, want %s -> %s", got.From, got.To, tt.state, tt.wantTo)
			}
			if !reflect.DeepEqual(view(got.Guards), view(tt.want)) {
				t.Errorf("guards = %+v, want %+v", view(got.Guards), view(tt.want))
			}
			if got.Summary != s {
				t.Errorf("summary = %q, want 去首尾空白后的 %q", got.Summary, s)
			}
			if view(tt.in) != before {
				t.Errorf("入参 guards 被修改: %+v -> %+v", before, view(tt.in))
			}
		})
	}
}

// TestApplyAnyStateRules 覆盖规则 15、16：任意非终态可 PROTOCOL_ERROR 熔断或 ABORT_TASK 中止，守卫计数不变。
func TestApplyAnyStateRules(t *testing.T) {
	for _, state := range States {
		if IsTerminal(state) {
			continue
		}
		in := Guards{CodeRetries: 1, MaxCodeRetries: 3, ReviewBounces: 2, MaxReviewBounces: 3, LastCodeError: ptr("e"), LastReviewRejection: ptr("r")}

		got, err := Apply(state, in, Step{Event: EventProtocolError, Summary: "协议错误"})
		if err != nil {
			t.Fatalf("%s + PROTOCOL_ERROR 返回错误: %v", state, err)
		}
		want := in
		want.BlockReason = ptr("协议错误")
		if got.To != StateBlocked || !reflect.DeepEqual(got.Guards, want) {
			t.Errorf("%s + PROTOCOL_ERROR = (%s, %+v), want (BLOCKED, %+v)", state, got.To, view(got.Guards), view(want))
		}

		got, err = Apply(state, in, Step{Event: EventAbortTask, Summary: "放弃"})
		if err != nil {
			t.Fatalf("%s + ABORT_TASK 返回错误: %v", state, err)
		}
		if got.To != StateAborted || !reflect.DeepEqual(got.Guards, in) {
			t.Errorf("%s + ABORT_TASK = (%s, %+v), want (ABORTED, %+v)", state, got.To, view(got.Guards), view(in))
		}
	}
}

func TestApplyCodeFailed(t *testing.T) {
	g := NewGuards(3, 3)

	// max_code_retries=3：前 3 次失败各放行一次重试，留在 CODING（自迁移），计数累加并更新 last_code_error。
	for i := 1; i <= 3; i++ {
		summary := "第 " + strconv.Itoa(i) + " 次失败"
		got, err := Apply(StateCoding, g, Step{Event: EventCodeFailed, Summary: summary})
		if err != nil {
			t.Fatalf("第 %d 次 CODE_FAILED 返回错误: %v", i, err)
		}
		want := Guards{CodeRetries: i, MaxCodeRetries: 3, MaxReviewBounces: 3, LastCodeError: ptr(summary)}
		if got.To != StateCoding || !reflect.DeepEqual(got.Guards, want) {
			t.Fatalf("第 %d 次 CODE_FAILED = (%s, %+v), want (CODING, %+v)", i, got.To, view(got.Guards), view(want))
		}
		g = got.Guards
	}

	// 第 4 次失败：3 次重试额度已用完，熔断。熔断的这一次不再计数，last_code_error 保留上一次放行时的摘要。
	got, err := Apply(StateCoding, g, Step{Event: EventCodeFailed, Summary: "第 4 次失败"})
	if err != nil {
		t.Fatalf("第 4 次 CODE_FAILED 返回错误: %v", err)
	}
	want := Guards{CodeRetries: 3, MaxCodeRetries: 3, MaxReviewBounces: 3,
		LastCodeError: ptr("第 3 次失败"), BlockReason: ptr("[CODE_RETRY_EXCEEDED] 第 4 次失败")}
	if got.To != StateBlocked || !reflect.DeepEqual(got.Guards, want) {
		t.Errorf("第 4 次 CODE_FAILED = (%s, %+v), want (BLOCKED, %+v)", got.To, view(got.Guards), view(want))
	}
}

// TestApplyRetryLimitBoundary 固化两个阈值统一的边界：max_* = N 表示最多允许自动重试 / 打回 N 次——
// 前 N 次触发各放行一次并计数，第 N+1 次触发时熔断且不再计数；N = 0 时首次触发即熔断。
func TestApplyRetryLimitBoundary(t *testing.T) {
	const (
		codeSummary   = "开发失败"
		reviewSummary = "审查打回"
		codeReason    = "[CODE_RETRY_EXCEEDED] 开发失败"
		reviewReason  = "[REVIEW_BOUNCE_LIMIT] 审查打回"
	)
	for _, n := range []int{0, 1, 3, 5} {
		t.Run("N="+strconv.Itoa(n), func(t *testing.T) {
			// CODE_FAILED：CODING 上的自迁移。
			g := NewGuards(n, n)
			for i := 1; i <= n; i++ {
				got, err := Apply(StateCoding, g, Step{Event: EventCodeFailed, Summary: codeSummary})
				if err != nil || got.To != StateCoding || got.Guards.CodeRetries != i || got.Guards.BlockReason != nil {
					t.Fatalf("第 %d 次 CODE_FAILED = (%s, %+v, %v), want (CODING, code_retries=%d)", i, got.To, view(got.Guards), err, i)
				}
				g = got.Guards
			}
			got, err := Apply(StateCoding, g, Step{Event: EventCodeFailed, Summary: codeSummary})
			if reason := deref(got.Guards.BlockReason); err != nil || got.To != StateBlocked || got.Guards.CodeRetries != n || reason != codeReason {
				t.Errorf("第 %d 次 CODE_FAILED = (%s, %+v, %v), want (BLOCKED, code_retries=%d, %s)", n+1, got.To, view(got.Guards), err, n, codeReason)
			}

			// REVIEW_REJECTED：打回后回到 CODING，需重新提交才能再次打回。
			g, state := NewGuards(n, n), StateReviewing
			for i := 1; i <= n; i++ {
				got, err := Apply(state, g, Step{Event: EventReviewRejected, Summary: reviewSummary})
				if err != nil || got.To != StateCoding || got.Guards.ReviewBounces != i || got.Guards.BlockReason != nil {
					t.Fatalf("第 %d 次 REVIEW_REJECTED = (%s, %+v, %v), want (CODING, review_bounces=%d)", i, got.To, view(got.Guards), err, i)
				}
				next, err := Apply(StateCoding, got.Guards, Step{Event: EventCodeSubmitted, Summary: "重新提交"})
				if err != nil || next.To != StateReviewing {
					t.Fatalf("第 %d 次 CODE_SUBMITTED = (%s, %v), want REVIEWING", i, next.To, err)
				}
				g, state = next.Guards, StateReviewing
			}
			got, err = Apply(state, g, Step{Event: EventReviewRejected, Summary: reviewSummary})
			if reason := deref(got.Guards.BlockReason); err != nil || got.To != StateBlocked || got.Guards.ReviewBounces != n || reason != reviewReason {
				t.Errorf("第 %d 次 REVIEW_REJECTED = (%s, %+v, %v), want (BLOCKED, review_bounces=%d, %s)", n+1, got.To, view(got.Guards), err, n, reviewReason)
			}
		})
	}
}

func TestApplyReviewRejected(t *testing.T) {
	g := Guards{CodeRetries: 2, MaxCodeRetries: 3, MaxReviewBounces: 3, LastCodeError: ptr("残留")}

	// 前 3 次打回：回退 CODING，review_bounces 累加，code_retries 归零并更新 last_review_rejection；
	// 规范未要求清空 last_code_error，旧锚点原样保留（直到下一次 CODE_SUBMITTED 才清空）。
	for i := 1; i <= 3; i++ {
		got, err := Apply(StateReviewing, g, Step{Event: EventReviewRejected, Summary: "问题"})
		if err != nil {
			t.Fatalf("第 %d 次 REVIEW_REJECTED 返回错误: %v", i, err)
		}
		want := Guards{MaxCodeRetries: 3, ReviewBounces: i, MaxReviewBounces: 3, LastReviewRejection: ptr("问题")}
		if i == 1 {
			want.LastCodeError = ptr("残留")
		}
		if got.To != StateCoding || !reflect.DeepEqual(got.Guards, want) {
			t.Fatalf("第 %d 次 REVIEW_REJECTED = (%s, %+v), want (CODING, %+v)", i, got.To, view(got.Guards), view(want))
		}
		g = got.Guards

		// 回到 REVIEWING 以便再次打回。
		next, err := Apply(StateCoding, g, Step{Event: EventCodeSubmitted, Summary: "重新提交"})
		if err != nil || next.To != StateReviewing {
			t.Fatalf("第 %d 次 CODE_SUBMITTED = (%s, %v), want REVIEWING", i, next.To, err)
		}
		g = next.Guards
	}

	// 第 4 次打回：review_bounces 已达阈值，熔断，计数不再变化。
	got, err := Apply(StateReviewing, g, Step{Event: EventReviewRejected, Summary: "第四次打回"})
	if err != nil {
		t.Fatalf("第 4 次 REVIEW_REJECTED 返回错误: %v", err)
	}
	want := Guards{MaxCodeRetries: 3, ReviewBounces: 3, MaxReviewBounces: 3, LastReviewRejection: ptr("问题"), BlockReason: ptr("[REVIEW_BOUNCE_LIMIT] 第四次打回")}
	if got.To != StateBlocked || !reflect.DeepEqual(got.Guards, want) {
		t.Errorf("第 4 次 REVIEW_REJECTED = (%s, %+v), want (BLOCKED, %+v)", got.To, view(got.Guards), view(want))
	}
}

func TestApplySameIssueBlocksImmediately(t *testing.T) {
	tests := []struct {
		name       string
		state      State
		event      Event
		summary    string
		wantReason string
	}{
		{"CODE_FAILED 同一问题", StateCoding, EventCodeFailed, "又是同一个空指针", "[CODE_STALLED] 又是同一个空指针"},
		{"REVIEW_REJECTED 同一问题", StateReviewing, EventReviewRejected, "还是没处理边界", "[REVIEW_STALLED_SAME_ISSUE] 还是没处理边界"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Apply(tt.state, NewGuards(3, 3), Step{Event: tt.event, Summary: tt.summary, IsSameIssue: true})
			if err != nil {
				t.Fatalf("Apply 返回错误: %v", err)
			}
			want := Guards{MaxCodeRetries: 3, MaxReviewBounces: 3, BlockReason: ptr(tt.wantReason)}
			if got.To != StateBlocked || !reflect.DeepEqual(got.Guards, want) {
				t.Errorf("= (%s, %+v), want (BLOCKED, %+v)", got.To, view(got.Guards), view(want))
			}
		})
	}
}

func TestApplyHumanResume(t *testing.T) {
	blocked := Guards{
		CodeRetries: 2, MaxCodeRetries: 3,
		ReviewBounces: 1, MaxReviewBounces: 3,
		LastCodeError: ptr("e"), LastReviewRejection: ptr("r"), BlockReason: ptr("[CODE_RETRY_EXCEEDED] e"),
	}
	for _, target := range []State{StateDesigning, StateCoding, StateReviewing} {
		got, err := Apply(StateBlocked, blocked, Step{Event: EventHumanResume, Summary: "人工已排障", TargetState: target})
		if err != nil {
			t.Fatalf("HUMAN_RESUME -> %s 返回错误: %v", target, err)
		}
		// 规则 14：只重置 code_retries 并清空三个锚点，review_bounces 保持不变。
		want := Guards{MaxCodeRetries: 3, ReviewBounces: 1, MaxReviewBounces: 3}
		if got.To != target || !reflect.DeepEqual(got.Guards, want) {
			t.Errorf("HUMAN_RESUME -> %s = (%s, %+v), want (%s, %+v)", target, got.To, view(got.Guards), target, view(want))
		}
	}

	for _, target := range []State{"", StateCreated, StateBlocked, StateDone, StateWaitSpecApproval, StateWaitFinalApproval, StateAborted, "coding"} {
		_, err := Apply(StateBlocked, blocked, Step{Event: EventHumanResume, Summary: "x", TargetState: target})
		if !hasCode(err, CodeInvalidArgument) {
			t.Errorf("HUMAN_RESUME target_state=%q 的错误 = %v, want [INVALID_ARGUMENT]", target, err)
		}
	}
}

func TestApplyRejected(t *testing.T) {
	tests := []struct {
		name    string
		state   State
		step    Step
		wantErr string // 期望的错误码
		wantSub string // 错误文本必须包含的提示
	}{
		{"未知事件", StateCoding, Step{Event: "DEPLOY", Summary: "x"}, CodeUnknownEvent, ""},
		{"未知状态", "PAUSED", Step{Event: EventAbortTask, Summary: "x"}, CodeInvalidArgument, ""},
		{"状态与事件不匹配", StateCreated, Step{Event: EventSpecReady, Summary: "x"}, CodeIllegalTransition, "可用事件: START_DESIGN, PROTOCOL_ERROR, ABORT_TASK"},
		{"终态不接受 ABORT_TASK", StateDone, Step{Event: EventAbortTask, Summary: "x"}, CodeIllegalTransition, "终态"},
		{"终态不接受 PROTOCOL_ERROR", StateAborted, Step{Event: EventProtocolError, Summary: "x"}, CodeIllegalTransition, "终态"},
		{"终态不接受业务事件", StateDone, Step{Event: EventFinalApproved, Summary: "x"}, CodeIllegalTransition, "终态"},
		{"非 BLOCKED 不能 HUMAN_RESUME", StateCoding, Step{Event: EventHumanResume, Summary: "x", TargetState: StateCoding}, CodeIllegalTransition, ""},
		{"summary 为空", StateCoding, Step{Event: EventCodeSubmitted, Summary: "   "}, CodeInvalidArgument, "summary"},
		{"普通事件带 target_state", StateCoding, Step{Event: EventCodeSubmitted, Summary: "x", TargetState: StateReviewing}, CodeInvalidArgument, "target_state"},
		{"无关事件带 is_same_issue", StateCoding, Step{Event: EventCodeSubmitted, Summary: "x", IsSameIssue: true}, CodeInvalidArgument, "is_same_issue"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := Guards{CodeRetries: 1, MaxCodeRetries: 3, BlockReason: ptr("旧")}
			before := view(in)
			_, err := Apply(tt.state, in, tt.step)
			if !hasCode(err, tt.wantErr) {
				t.Fatalf("错误 = %v, want [%s]", err, tt.wantErr)
			}
			if tt.wantSub != "" && !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("错误 %q 不包含 %q", err, tt.wantSub)
			}
			if view(in) != before {
				t.Errorf("被拒绝的迁移修改了入参: %+v -> %+v", before, view(in))
			}
		})
	}
}

func TestApplySummaryTruncation(t *testing.T) {
	long := strings.Repeat("超", MaxSummaryRunes+20)

	got, err := Apply(StateCoding, NewGuards(3, 3), Step{Event: EventCodeFailed, Summary: long, IsSameIssue: true})
	if err != nil {
		t.Fatalf("Apply 返回错误: %v", err)
	}
	if want := strings.Repeat("超", MaxSummaryRunes); got.Summary != want {
		t.Errorf("summary 长度 = %d 字符, want %d", len([]rune(got.Summary)), MaxSummaryRunes)
	}
	if want := "[CODE_STALLED] " + strings.Repeat("超", MaxSummaryRunes); deref(got.Guards.BlockReason) != want {
		t.Errorf("block_reason 使用了未截断的摘要")
	}
}

// TestApplyExhaustive 穷举全部 (state, event)：合法性必须与 AllowedEvents 一致，结果状态必须已定义，阈值不可被改写。
func TestApplyExhaustive(t *testing.T) {
	for _, state := range States {
		for _, event := range Events {
			in := Guards{CodeRetries: 1, MaxCodeRetries: 3, ReviewBounces: 1, MaxReviewBounces: 3}
			step := Step{Event: event, Summary: "s"}
			if event == EventHumanResume {
				step.TargetState = StateCoding
			}
			got, err := Apply(state, in, step)
			legal := slices.Contains(AllowedEvents(state), event)

			switch {
			case legal && err != nil:
				t.Errorf("%s + %s 应合法，却返回错误: %v", state, event, err)
			case !legal && !hasCode(err, CodeIllegalTransition):
				t.Errorf("%s + %s 应非法，却得到 (%s, %v)", state, event, got.To, err)
			case legal && (!ValidState(got.To) || got.Guards.MaxCodeRetries != 3 || got.Guards.MaxReviewBounces != 3):
				t.Errorf("%s + %s 结果异常: (%s, %+v)", state, event, got.To, view(got.Guards))
			}
		}
	}
}

func TestErrorIs(t *testing.T) {
	_, err := Apply(StateDone, NewGuards(3, 3), Step{Event: EventAbortTask, Summary: "x"})
	if !errors.Is(err, &Error{Code: CodeIllegalTransition}) {
		t.Errorf("errors.Is 未能按错误码匹配: %v", err)
	}
	if errors.Is(err, &Error{Code: CodeInvalidArgument}) {
		t.Errorf("errors Is 误匹配了其他错误码: %v", err)
	}
	if !strings.HasPrefix(err.Error(), "[ILLEGAL_TRANSITION] ") {
		t.Errorf("错误文本未带错误码前缀: %q", err)
	}
}

func hasCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}
