package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"state-maestro/internal/fsm"
)

// maxObjectBytes 是 evidence / metadata 单个字段序列化后的体积上限。
const maxObjectBytes = 64 << 10

// mergePatch 按「顶层键覆盖、值为 null 即删除」的语义把 patch 合并进 base，不修改入参，
// 返回合并后对象的紧凑 JSON（map 键按字典序输出，存储表示确定）。
func mergePatch(field string, base, patch map[string]any) (string, error) {
	if len(patch) == 0 {
		return marshalChecked(field, base)
	}
	out := make(map[string]any, len(base)+len(patch))
	maps.Copy(out, base)
	for k, v := range patch {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return marshalChecked(field, out)
}

// normalizeObject 把可选输入归一为非 nil 对象，返回其紧凑 JSON。
func normalizeObject(field string, in map[string]any) (string, error) {
	if in == nil {
		in = map[string]any{}
	}
	return marshalChecked(field, in)
}

// marshalChecked 序列化对象并校验体积：这里只存证据引用，不存子 Bot 的执行日志或大段内容。
func marshalChecked(field string, m map[string]any) (string, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return "", NewError(fsm.CodeInvalidArgument, "%s 含无法序列化为 JSON 的值: %v", field, err)
	}
	if len(raw) > maxObjectBytes {
		return "", NewError(fsm.CodeInvalidArgument,
			"%s 序列化后为 %d 字节，超过 %d 字节上限；只应存放引用（文件路径、文件名、Git ref 等），不要存放大段内容",
			field, len(raw), maxObjectBytes)
	}
	return string(raw), nil
}

// decodeObject 解析 JSON 对象；数字保持 json.Number，避免回写时失真。
func decodeObject(raw string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	m := map[string]any{}
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("解析 JSON 对象失败: %w", err)
	}
	return m, nil
}

// maxBriefRunes 是看板摘要里单个字符串的截断上限。
const maxBriefRunes = 200

// summarizeMetadata 提取 metadata 的顶层标量作为看板摘要：字符串截断，嵌套值与 null 丢弃。
func summarizeMetadata(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch v := v.(type) {
		case string:
			if r := []rune(v); len(r) > maxBriefRunes {
				out[k] = string(r[:maxBriefRunes])
			} else {
				out[k] = v
			}
		case bool, float64, json.Number:
			out[k] = v
		}
	}
	return out
}
