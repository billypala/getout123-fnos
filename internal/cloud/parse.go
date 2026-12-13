package cloud

import (
	"encoding/json"
	"strconv"
	"strings"
)

// 123 的返回字段大小写和类型在不同接口上并不统一（有 FileId / fileId、Size 有时是字符串），
// 这里统一做宽松取值，避免因为一个字段名就整条链路报错。

// toInt64 把任意 JSON 数值/字符串转成 int64。
func toInt64(v any) int64 {
	switch t := v.(type) {
	case nil:
		return 0
	case float64:
		return int64(t)
	case json.Number:
		n, _ := t.Int64()
		return n
	case int:
		return int64(t)
	case int64:
		return t
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int64(f)
		}
		return 0
	case bool:
		if t {
			return 1
		}
		return 0
	default:
		return 0
	}
}

// toStr 把任意 JSON 值转成字符串。
func toStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

// deepPick 在 map 里按候选键名找值，最多下探两层（有些接口把数据套在子对象里）。
func deepPick(m map[string]any, depth int, keys ...string) (any, bool) {
	if m == nil || depth < 0 {
		return nil, false
	}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v, true
		}
	}
	// 大小写不敏感再找一輪
	for _, k := range keys {
		for mk, mv := range m {
			if strings.EqualFold(mk, k) && mv != nil {
				return mv, true
			}
		}
	}
	if depth == 0 {
		return nil, false
	}
	for _, mv := range m {
		if sub, ok := mv.(map[string]any); ok {
			if v, ok := deepPick(sub, depth-1, keys...); ok {
				return v, true
			}
		}
	}
	return nil, false
}

func pickInt(m map[string]any, keys ...string) (int64, bool) {
	v, ok := deepPick(m, 1, keys...)
	if !ok {
		return 0, false
	}
	return toInt64(v), true
}

func pickStr(m map[string]any, keys ...string) (string, bool) {
	v, ok := deepPick(m, 1, keys...)
	if !ok {
		return "", false
	}
	s := toStr(v)
	return s, s != ""
}

// toMap 把 RawMessage 解成 map，失败返回 nil。
func toMap(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}
