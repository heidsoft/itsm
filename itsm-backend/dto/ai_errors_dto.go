package dto

import "errors"

var ErrAIAnalysisUnavailable = errors.New("AI incident analysis unavailable")

var ErrFeedbackNotFound = errors.New("ai feedback row not found")

// ErrFeedbackContentChanged 表示决策方读到的内容指纹与库内当前指纹不一致：
// 「审批后操作参数发生变化，必须重新评估并重新审批」（V3.0 §10）。
// 映射为 409 冲突，而不是 400 参数错误——请求本身合法，是资源状态变了。
var ErrFeedbackContentChanged = errors.New("ai feedback content changed, re-evaluation required")
