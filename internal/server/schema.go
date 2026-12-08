package server

import "github.com/google/jsonschema-go/jsonschema"

// inputSchema 推断 In 的入参 schema，并给 enums 里的字段补上 enum 约束。
// jsonschema-go 只能从 Go 类型推断出 string，合法取值需在此显式声明；
// 清单直接取自状态机的定义，schema、参数校验与错误提示因此不会各写一份。
func inputSchema[In any](enums map[string][]any) *jsonschema.Schema {
	s := inferSchema[In]()
	for field, values := range enums {
		s.Properties[field].Enum = values
	}
	return s
}

// outputSchema 推断 Out 的出参 schema，并把 arrays 里的列表字段声明为纯 array。
// jsonschema-go 默认把切片推断为 ["null", "array"]；这几个字段为空时服务端返回 []，不会是 null。
func outputSchema[Out any](arrays ...string) *jsonschema.Schema {
	s := inferSchema[Out]()
	for _, field := range arrays {
		s.Properties[field].Type, s.Properties[field].Types = "array", nil
	}
	return s
}

// inferSchema 推断 T 的 JSON Schema，结果与 SDK 对同一类型的默认推断一致。
func inferSchema[T any]() *jsonschema.Schema {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err) // 静态类型转不成 schema，属于编码错误
	}
	return s
}

// enumOf 把字符串枚举清单转成 schema 的 enum 值。
func enumOf[T ~string](values []T) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return out
}
