package decisionbinding

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFingerprintIsKeyOrderIndependent 是本包的核心不变量：
// 同一份内容，无论 map 键的插入顺序如何，指纹必须完全相同。
//
// 这条一旦破了，「内容变化须重新审批」的判据就退化成随机噪声——同一份
// 建议在不同进程里算出不同指纹，决策时永远判定为「内容已变」，
// 每次采纳都要重新评估，整个审批流直接瘫痪。
func TestFingerprintIsKeyOrderIndependent(t *testing.T) {
	first, err := Fingerprint(map[string]interface{}{
		"category":   "network",
		"priority":   "P1",
		"confidence": 0.82,
		"reasoning":  "疑似链路抖动",
	})
	require.NoError(t, err)
	require.NotEmpty(t, first)

	// 同一批键，插入顺序不同。
	second, err := Fingerprint(map[string]interface{}{
		"reasoning":  "疑似链路抖动",
		"confidence": 0.82,
		"priority":   "P1",
		"category":   "network",
	})
	require.NoError(t, err)
	assert.Equal(t, first, second, "map 键序不得影响指纹")

	// 经 JSON 序列化-反序列化往返后仍相同（模拟落库再读出的路径）。
	raw, err := json.Marshal(map[string]interface{}{
		"category": "network", "priority": "P1", "confidence": 0.82, "reasoning": "疑似链路抖动",
	})
	require.NoError(t, err)
	var roundTrip map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &roundTrip))
	third, err := Fingerprint(roundTrip)
	require.NoError(t, err)
	assert.Equal(t, first, third, "JSON 往返不得改变指纹")
}

// TestContentFingerprintIsKeyOrderIndependent 锁住内容级入口的同一不变量：
// 内容绑定场景走的是 ContentFingerprint（文本入口），它必须同样键序无关。
func TestContentFingerprintIsKeyOrderIndependent(t *testing.T) {
	first, err := ContentFingerprint(`{"b":2,"a":1,"c":{"y":1,"x":2}}`)
	require.NoError(t, err)
	require.NotEmpty(t, first)

	second, err := ContentFingerprint(`{"c":{"x":2,"y":1},"a":1,"b":2}`)
	require.NoError(t, err)
	assert.Equal(t, first, second, "内容文本的键序不得影响指纹")

	// 纯文本走原字节哈希。
	text, err := ContentFingerprint("这是一段摘要正文")
	require.NoError(t, err)
	require.NotEmpty(t, text)
	same, err := ContentFingerprint("这是一段摘要正文")
	require.NoError(t, err)
	assert.Equal(t, text, same)
}

// TestFingerprintDiffersForDifferentContent 锁住「内容变了指纹必变」——
// 这是判据能识别内容变化的另一半。
func TestFingerprintDiffersForDifferentContent(t *testing.T) {
	base, err := Fingerprint(map[string]interface{}{"category": "network", "priority": "P1"})
	require.NoError(t, err)

	changed, err := Fingerprint(map[string]interface{}{"category": "software", "priority": "P1"})
	require.NoError(t, err)
	assert.NotEqual(t, base, changed, "内容不同必须算出不同指纹")

	// 嵌套结构的变化也要被识别。
	nestedBase, err := Fingerprint(map[string]interface{}{
		"actions": []interface{}{map[string]interface{}{"type": "restart", "target": "node-a"}},
	})
	require.NoError(t, err)
	nestedChanged, err := Fingerprint(map[string]interface{}{
		"actions": []interface{}{map[string]interface{}{"type": "restart", "target": "node-b"}},
	})
	require.NoError(t, err)
	assert.NotEqual(t, nestedBase, nestedChanged, "嵌套内容变化必须被识别")
}

// TestFingerprintKeepsArrayOrder 锁住数组顺序语义：
// 数组顺序承载含义（步骤先后），重排必须改变指纹。
func TestFingerprintKeepsArrayOrder(t *testing.T) {
	first, err := Fingerprint([]interface{}{"restart", "verify", "notify"})
	require.NoError(t, err)
	second, err := Fingerprint([]interface{}{"verify", "restart", "notify"})
	require.NoError(t, err)
	assert.NotEqual(t, first, second, "数组顺序承载语义，重排必须改变指纹")
}

// TestFingerprintNilMeansNoContent 锁住「无内容 = 空串」的语义：
// 空串不得被当成一个真实指纹，否则两个都无内容的行会「相等」，
// 假装通过了内容比对。
func TestFingerprintNilMeansNoContent(t *testing.T) {
	empty, err := Fingerprint(nil)
	require.NoError(t, err)
	assert.Empty(t, empty, "nil 内容必须返回空串而非某个真实指纹")

	emptyContent, err := ContentFingerprint("")
	require.NoError(t, err)
	assert.Empty(t, emptyContent, "空内容文本必须返回空串")

	// 空 map 是「有内容但为空」，与 nil 不同——指纹必须非空且稳定。
	emptyMap, err := Fingerprint(map[string]interface{}{})
	require.NoError(t, err)
	assert.NotEmpty(t, emptyMap, "空 map 是有内容的边界，不得与 nil 混为一谈")

	again, err := Fingerprint(map[string]interface{}{})
	require.NoError(t, err)
	assert.Equal(t, emptyMap, again)
}

// TestFingerprintIsDeterministicAcrossCalls 锁住确定性：
// 同一内容多次调用必须恒等（不能掺入时间戳或随机数）。
//
// 判据是「所有次算出的值集合大小 == 1」，而不是「每次都不等于上次」——
// 后者会把第二次调用必然判为失败。
func TestFingerprintIsDeterministicAcrossCalls(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		fp, err := Fingerprint(map[string]interface{}{"a": 1, "b": "x", "c": []interface{}{1, 2, 3}})
		require.NoError(t, err)
		require.NotEmpty(t, fp)
		seen[fp] = true
	}
	require.Len(t, seen, 1, "同一内容反复计算必须恒等，不得漂移")
}

// TestFingerprintHandlesUnserializableValue 锁住错误处理：
// 算不出指纹必须报错，不得静默降级成空串。
func TestFingerprintHandlesUnserializableValue(t *testing.T) {
	_, err := Fingerprint(map[string]interface{}{"fn": func() {}})
	require.Error(t, err, "不可序列化的值必须报错，不得静默降级为空串")

	_, err = CanonicalJSON(func() {})
	require.Error(t, err)
}
