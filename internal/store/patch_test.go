package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"state-maestro/internal/fsm"
)

func TestMergePatch(t *testing.T) {
	base := map[string]any{"spec_files": []any{"docs/a.md"}, "keep": "k", "n": 1}
	baseBefore := jsonText(t, base)

	// 空 patch：原样返回。
	got, err := mergePatch("evidence", base, nil)
	if err != nil || got != `{"keep":"k","n":1,"spec_files":["docs/a.md"]}` {
		t.Errorf("空 patch = (%s, %v)", got, err)
	}
	got, err = mergePatch("evidence", base, map[string]any{})
	if err != nil || got != `{"keep":"k","n":1,"spec_files":["docs/a.md"]}` {
		t.Errorf("空对象 patch = (%s, %v)", got, err)
	}

	// 新增、覆盖、null 删除。
	patch := map[string]any{"spec_files": []any{"docs/b.md"}, "git_ref": "abc123", "keep": nil}
	patchBefore := jsonText(t, patch)
	got, err = mergePatch("evidence", base, patch)
	if err != nil || got != `{"git_ref":"abc123","n":1,"spec_files":["docs/b.md"]}` {
		t.Errorf("合并结果 = (%s, %v)", got, err)
	}
	// 入参不被修改。
	if jsonText(t, base) != baseBefore || jsonText(t, patch) != patchBefore {
		t.Error("合并修改了入参")
	}

	// 键序确定：插入顺序不同，输出相同。
	a, _ := mergePatch("evidence", map[string]any{"x": 1, "y": 2}, nil)
	b, _ := mergePatch("evidence", map[string]any{"y": 2, "x": 1}, nil)
	if a != `{"x":1,"y":2}` || a != b {
		t.Errorf("键序不确定: %q vs %q", a, b)
	}

	// 删掉最后一个键后是空对象。
	got, err = mergePatch("evidence", map[string]any{"only": 1}, map[string]any{"only": nil})
	if err != nil || got != `{}` {
		t.Errorf("全删除 = (%s, %v)", got, err)
	}
}

func TestMarshalCheckedLimitsSize(t *testing.T) {
	// 恰好到上限：允许。
	atLimit := map[string]any{"k": strings.Repeat("x", maxObjectBytes-len(`{"k":""}`))}
	if _, err := marshalChecked("evidence", atLimit); err != nil {
		t.Errorf("恰好到上限被拒绝: %v", err)
	}
	// 超过上限：拒绝并指出字段名。
	_, err := marshalChecked("evidence", map[string]any{"k": strings.Repeat("x", maxObjectBytes)})
	assertCode(t, err, fsm.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "evidence") || !strings.Contains(err.Error(), "65536") {
		t.Errorf("错误未说明字段与上限: %v", err)
	}
	// 无法序列化为 JSON 的值。
	_, err = marshalChecked("metadata", map[string]any{"f": func() {}})
	assertCode(t, err, fsm.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "无法序列化") {
		t.Errorf("错误未说明原因: %v", err)
	}
}

func TestNormalizeObject(t *testing.T) {
	got, err := normalizeObject("evidence", nil)
	if err != nil || got != "{}" {
		t.Errorf("nil = (%s, %v), want {}", got, err)
	}
	got, err = normalizeObject("evidence", map[string]any{"a": 1})
	if err != nil || got != `{"a":1}` {
		t.Errorf("对象 = (%s, %v)", got, err)
	}
}

func TestDecodeObject(t *testing.T) {
	got, err := decodeObject(`{"n": 12345678901234567890, "big": 1e21, "s": "x", "list": [1, "a", null], "o": {"k": "v"}}`)
	if err != nil {
		t.Fatal(err)
	}
	// 数字保持 json.Number，回写不失真。
	if n, ok := got["n"].(json.Number); !ok || n.String() != "12345678901234567890" {
		t.Errorf("n = %#v, want json.Number(12345678901234567890)", got["n"])
	}
	if b, ok := got["big"].(json.Number); !ok || b.String() != "1e21" {
		t.Errorf("big = %#v, want json.Number(1e21)", got["big"])
	}
	want := map[string]any{"s": "x", "list": []any{json.Number("1"), "a", nil}, "o": map[string]any{"k": "v"}}
	for k, v := range want {
		if !reflect.DeepEqual(got[k], v) {
			t.Errorf("%s = %#v, want %#v", k, got[k], v)
		}
	}
	// JSON 文本确定：同一对象两次编码结果一致。
	first, _ := json.Marshal(got)
	second, _ := json.Marshal(got)
	if string(first) != string(second) {
		t.Errorf("编码结果不确定: %s vs %s", first, second)
	}

	if _, err := decodeObject(`not json`); err == nil {
		t.Error("非法 JSON 未报错")
	}
}

func TestSummarizeMetadata(t *testing.T) {
	long := strings.Repeat("长", maxBriefRunes+10)
	in := map[string]any{
		"title": "登录改造", "short": "一句话", "long": long,
		"points": json.Number("3"), "ratio": 0.5, "blocked": true,
		"nothing": nil, "nested": map[string]any{"a": 1}, "list": []any{1},
	}
	got := summarizeMetadata(in)
	want := map[string]any{
		"title": "登录改造", "short": "一句话", "long": strings.Repeat("长", maxBriefRunes),
		"points": json.Number("3"), "ratio": 0.5, "blocked": true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("摘要 = %s, want %s", jsonText(t, got), jsonText(t, want))
	}
	if got := summarizeMetadata(map[string]any{}); got == nil || len(got) != 0 {
		t.Errorf("空 metadata 的摘要 = %v, want 空对象", got)
	}
}
