package fsm

import (
	"reflect"
	"testing"
)

func TestViewOf(t *testing.T) {
	tests := []struct {
		state       State
		wantAction  Action
		wantNextBot *string
	}{
		{StateCreated, ActionDispatchBot, &botDesigner},
		{StateDesigning, ActionDispatchBot, &botDesigner},
		{StateWaitSpecApproval, ActionWaitUser, nil},
		{StateCoding, ActionDispatchBot, &botCoder},
		{StateReviewing, ActionDispatchBot, &botReviewer},
		{StateWaitFinalApproval, ActionWaitUser, nil},
		{StateBlocked, ActionWaitUser, nil},
		{StateDone, ActionDone, nil},
		{StateAborted, ActionDone, nil},
	}
	for _, tt := range tests {
		got := ViewOf(tt.state)
		if got.Action != tt.wantAction {
			t.Errorf("ViewOf(%s).Action = %q, want %q", tt.state, got.Action, tt.wantAction)
		}
		if deref(got.NextBot) != deref(tt.wantNextBot) {
			t.Errorf("ViewOf(%s).NextBot = %v, want %v", tt.state, got.NextBot, tt.wantNextBot)
		}
		if got.Instruction == "" {
			t.Errorf("ViewOf(%s).Instruction 为空", tt.state)
		}
	}
}

func TestIsTerminal(t *testing.T) {
	for _, s := range States {
		want := s == StateDone || s == StateAborted
		if got := IsTerminal(s); got != want {
			t.Errorf("IsTerminal(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestAllowedEvents(t *testing.T) {
	tests := []struct {
		state State
		want  []Event
	}{
		{StateCreated, []Event{EventStartDesign, EventProtocolError, EventAbortTask}},
		{StateDesigning, []Event{EventSpecReady, EventNeedClarification, EventProtocolError, EventAbortTask}},
		{StateWaitSpecApproval, []Event{EventSpecApproved, EventSpecRejected, EventProtocolError, EventAbortTask}},
		{StateCoding, []Event{EventCodeSubmitted, EventCodeFailed, EventSpecDefect, EventProtocolError, EventAbortTask}},
		{StateReviewing, []Event{EventReviewApproved, EventReviewRejected, EventProtocolError, EventAbortTask}},
		{StateWaitFinalApproval, []Event{EventFinalApproved, EventFinalRejectedToCode, EventFinalRejectedToDesign, EventProtocolError, EventAbortTask}},
		{StateBlocked, []Event{EventHumanResume, EventProtocolError, EventAbortTask}},
		{StateDone, nil},
		{StateAborted, nil},
	}
	for _, tt := range tests {
		if got := AllowedEvents(tt.state); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("AllowedEvents(%s) = %v, want %v", tt.state, got, tt.want)
		}
	}
}

func TestValidEnums(t *testing.T) {
	for _, s := range States {
		if !ValidState(s) {
			t.Errorf("ValidState(%s) = false", s)
		}
	}
	for _, e := range Events {
		if !ValidEvent(e) {
			t.Errorf("ValidEvent(%s) = false", e)
		}
	}
	for _, a := range Actors {
		if !ValidActor(a) {
			t.Errorf("ValidActor(%s) = false", a)
		}
	}

	for _, s := range []State{"", "done", "FINISHED"} {
		if ValidState(s) {
			t.Errorf("ValidState(%q) = true", s)
		}
	}
	for _, e := range []Event{"", "spec_ready", "DEPLOY"} {
		if ValidEvent(e) {
			t.Errorf("ValidEvent(%q) = true", e)
		}
	}
	for _, a := range []Actor{"", "Leader", "bot"} {
		if ValidActor(a) {
			t.Errorf("ValidActor(%q) = true", a)
		}
	}
}

// TestEnumLists 固定对外枚举清单的取值与顺序：工具 schema 的 enum 直接取自这些清单。
func TestEnumLists(t *testing.T) {
	tests := []struct {
		name string
		got  []string
		want []string
	}{
		{"States", stringsOf(States), []string{
			"CREATED", "DESIGNING", "WAIT_SPEC_APPROVAL", "CODING", "REVIEWING", "WAIT_FINAL_APPROVAL", "BLOCKED", "DONE", "ABORTED"}},
		{"Events", stringsOf(Events), []string{
			"START_DESIGN", "SPEC_READY", "NEED_CLARIFICATION", "SPEC_APPROVED", "SPEC_REJECTED",
			"CODE_SUBMITTED", "CODE_FAILED", "SPEC_DEFECT", "REVIEW_APPROVED", "REVIEW_REJECTED",
			"FINAL_APPROVED", "FINAL_REJECTED_TO_CODE", "FINAL_REJECTED_TO_DESIGN",
			"HUMAN_RESUME", "PROTOCOL_ERROR", "ABORT_TASK"}},
		{"Actors", stringsOf(Actors), []string{"leader", "designer", "coder", "reviewer", "user"}},
		{"ResumeTargets", stringsOf(ResumeTargets), []string{"DESIGNING", "CODING", "REVIEWING"}},
	}
	for _, tt := range tests {
		if !reflect.DeepEqual(tt.got, tt.want) {
			t.Errorf("%s = %v, want %v", tt.name, tt.got, tt.want)
		}
	}
}

// stringsOf 把字符串枚举清单转成 []string，便于整体比对。
func stringsOf[T ~string](in []T) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = string(v)
	}
	return out
}
