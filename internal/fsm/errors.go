package fsm

import (
	"fmt"
	"strings"
)

// 错误码：出现在错误文本的最前面（形如 "[ILLEGAL_TRANSITION] ..."），供 Agent 稳定识别。
const (
	// CodeUnknownEvent 表示事件名未定义。
	CodeUnknownEvent = "UNKNOWN_EVENT"
	// CodeIllegalTransition 表示 (state, event) 组合不在合法迁移规则内。
	CodeIllegalTransition = "ILLEGAL_TRANSITION"
	// CodeInvalidArgument 表示参数缺失、越界，或与事件不匹配。
	CodeInvalidArgument = "INVALID_ARGUMENT"
)

// Error 是领域错误；被拒绝的请求不会产生任何副作用。存储层的业务拒绝（如任务不存在）共用本类型。
type Error struct {
	Code string
	Msg  string
}

func (e *Error) Error() string { return "[" + e.Code + "] " + e.Msg }

// Is 让 errors.Is / errors.As 可以按错误码匹配：errors.Is(err, &fsm.Error{Code: fsm.CodeIllegalTransition})。
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

// NewError 构造一个带错误码的领域错误。
func NewError(code, format string, args ...any) error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// quoteEvents 把事件列表拼成 "A, B, C"。
func quoteEvents(events []Event) string {
	names := make([]string, len(events))
	for i, e := range events {
		names[i] = string(e)
	}
	return strings.Join(names, ", ")
}
