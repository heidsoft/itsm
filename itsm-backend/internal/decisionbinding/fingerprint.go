// Package decisionbinding 为人工决策记录提供稳定内容指纹。
//
// 为什么需要它（V3.0 §10）：
//
//	审批记录必须绑定具体操作内容、参数、目标资源、执行身份和有效期。
//	如果审批后操作参数发生变化，必须重新评估并重新审批。
//
// 「审批后参数变化」要能被判定，前提是有一个**可重复计算的判据**：同一份内容
// 算出的指纹必须永远相同，不同内容必须算出不同值，且这个值不能依赖 map
// 遍历顺序——Go 的 map 序列化顺序随机，若直接 json.Marshal 一个
// map[string]interface{}，同一份内容在不同进程里会得到不同的字节序列，
// 指纹随之漂移，判据就变成了随机噪声。
//
// 因此本包提供两件事：
//  1. CanonicalJSON：把任意 JSON 值规范化成**键序确定**的字节序列；
//  2. Fingerprint / ContentFingerprint：对内容取 SHA-256 并截断为定长十六进制串。
//
// 本包是纯函数包，不依赖 ent / dto / 共享服务层，可被域内与共享层同时引用。
package decisionbinding

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
)

// fingerprintHexLen 是指纹的十六进制字符长度。
//
// 取 32 位（16 字节 / 128 bit）：足以让偶然碰撞概率在本仓库的数据规模下
// 可忽略（生日界约 2^64 次调用才有 50% 碰撞概率），同时不会让审计表
// 变成一个浪费空间的长哈希桶。SHA-256 的完整 64 位十六进制在业务上
// 没有额外收益——判据是「相等 / 不相等」，不是「可逆溯源」。
const fingerprintHexLen = 32

// CanonicalJSON 把任意可 JSON 序列化的值规范化成键序确定的字节序列。
//
// 规范化规则：
//   - map 的键按**字节序升序**排列（不是 Go map 的随机遍历序）；
//   - 数组保持原有顺序（数组顺序本身承载语义，不可重排）；
//   - 数字保留原样（float64 经 json.Marshal 走最短可往返表示，同一数值
//     恒得同一字符串；int 与 float 的差异由调用方的类型契约决定）；
//   - 字符串按 JSON 标准转义。
//
// 返回错误的情形只有一种：值不可 JSON 序列化。调用方必须显式处理这个
// 错误——「算不出指纹」绝不能被静默降级成空串，因为空串会让后续的
// 「指纹相等」判定恒真，把内容变化变成静默放行。
func CanonicalJSON(v interface{}) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal canonical json: %w", err)
	}
	// 先反序列化到通用值，再按确定顺序重建：这一步把 map 的随机遍历序
	// 归一化为字节序，同时保持数组顺序不变。
	var generic interface{}
	if err := json.Unmarshal(raw, &generic); err != nil {
		return nil, fmt.Errorf("unmarshal canonical json: %w", err)
	}
	var out []byte
	out, err = appendCanonical(out, generic)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// appendCanonical 按确定顺序把 generic 值追加到 out。
func appendCanonical(out []byte, v interface{}) ([]byte, error) {
	switch t := v.(type) {
	case nil:
		return append(out, "null"...), nil
	case bool:
		return strconv.AppendBool(out, t), nil
	case float64:
		// json.Number 优先：保留原始字面量，避免 1.0 与 1 的表示差异
		// 在「同一内容不同来源」时造成指纹不等。
		return strconv.AppendFloat(out, t, 'g', -1, 64), nil
	case json.Number:
		return append(out, t.String()...), nil
	case string:
		encoded, err := json.Marshal(t)
		if err != nil {
			return nil, fmt.Errorf("marshal canonical string: %w", err)
		}
		return append(out, encoded...), nil
	case []interface{}:
		out = append(out, '[')
		for i, item := range t {
			if i > 0 {
				out = append(out, ',')
			}
			var err error
			out, err = appendCanonical(out, item)
			if err != nil {
				return nil, err
			}
		}
		return append(out, ']'), nil
	case map[string]interface{}:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out = append(out, '{')
		for i, k := range keys {
			if i > 0 {
				out = append(out, ',')
			}
			encodedKey, keyErr := json.Marshal(k)
			if keyErr != nil {
				return nil, fmt.Errorf("marshal canonical key: %w", keyErr)
			}
			out = append(out, encodedKey...)
			out = append(out, ':')
			var err error
			out, err = appendCanonical(out, t[k])
			if err != nil {
				return nil, err
			}
		}
		return append(out, '}'), nil
	default:
		return nil, fmt.Errorf("unsupported canonical json type %T", v)
	}
}

// Fingerprint 返回内容指纹：规范化字节序列的 SHA-256，截断为 32 位十六进制。
//
// 内容为 nil 时返回空串（表示「没有可绑定的内容」），**不是**一个真实指纹。
// 调用方必须区分「空串 = 无内容」与「某个指纹」：前者不应参与相等判定，
// 否则两个都无内容的行会「相等」而假装通过了内容比对。
func Fingerprint(v interface{}) (string, error) {
	if v == nil {
		return "", nil
	}
	canonical, err := CanonicalJSON(v)
	if err != nil {
		return "", err
	}
	return hashHex(canonical), nil
}

// FingerprintString 对字符串内容取指纹（便捷入口）。
func FingerprintString(s string) (string, error) {
	return Fingerprint(s)
}

// ContentFingerprint 对一段**内容文本**取指纹，是决策绑定场景的主入口。
//
// 与 Fingerprint 的区别：Fingerprint 作用于结构化值（会先规范化），
// ContentFingerprint 作用于已经是文本的内容（建议正文、摘要、预测明细
// 的 JSON 文本）。两者对同一语义的 JSON 文本给出相同指纹——因为合法
// JSON 会先被解析成通用值再规范化，键序无关。
//
// 纯文本（非 JSON）走原字节哈希：没有结构可言，字节就是内容。
//
// 空内容返回空串（表示「没有可绑定的内容」），不是某个真实指纹。
func ContentFingerprint(content string) (string, error) {
	if content == "" {
		return "", nil
	}
	// 合法 JSON：解析后规范化再哈希，键序无关。
	var generic interface{}
	if err := json.Unmarshal([]byte(content), &generic); err == nil {
		canonical, canonicalErr := CanonicalJSON(generic)
		if canonicalErr != nil {
			return "", canonicalErr
		}
		return hashHex(canonical), nil
	}
	// 非 JSON 文本：字节即内容。
	return hashHex([]byte(content)), nil
}

// hashHex 返回字节序列的 SHA-256 十六进制串，截断到 fingerprintHexLen。
func hashHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:fingerprintHexLen]
}
