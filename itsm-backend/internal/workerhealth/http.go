package workerhealth

import (
	"encoding/json"
	"net/http"
)

// livenessResponse 是 /healthz 的响应体：只包含 liveness 信号与原因。
type livenessResponse struct {
	Status         string   `json:"status"`
	Mode           string   `json:"mode"`
	Live           bool     `json:"live"`
	RuntimeStarted bool     `json:"runtimeStarted"`
	Reasons        []string `json:"reasons,omitempty"`
}

// dependenciesResponse 是 /healthz/dependencies 的响应体。
type dependenciesResponse struct {
	Status       string             `json:"status"`
	Mode         string             `json:"mode"`
	OK           bool               `json:"ok"`
	Dependencies []DependencyStatus `json:"dependencies"`
	Reasons      []string           `json:"reasons,omitempty"`
}

// NewHandler 返回 Worker 健康面的只读 HTTP 处理器：
//
//	GET /healthz                liveness（不访问外部依赖）
//	GET /readyz                 readiness（liveness + 消费循环心跳 + 依赖健康），完整快照
//	GET /healthz/dependencies   仅关键依赖健康
func NewHandler(t *Tracker) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if !allowReadMethod(w, r) {
			return
		}
		live, reasons := t.Liveness()
		payload := livenessResponse{
			Status:         statusWord(live),
			Mode:           t.Mode(),
			Live:           live,
			RuntimeStarted: t.runtimeStartedSnapshot(),
			Reasons:        reasons,
		}
		status := http.StatusOK
		if !live {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, payload)
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if !allowReadMethod(w, r) {
			return
		}
		snapshot := t.Snapshot()
		status := http.StatusOK
		if !snapshot.Ready {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, snapshot)
	})
	mux.HandleFunc("/healthz/dependencies", func(w http.ResponseWriter, r *http.Request) {
		if !allowReadMethod(w, r) {
			return
		}
		ok, reasons, deps := t.DependencySnapshot()
		payload := dependenciesResponse{
			Status:       statusWord(ok),
			Mode:         t.Mode(),
			OK:           ok,
			Dependencies: deps,
			Reasons:      reasons,
		}
		status := http.StatusOK
		if !ok {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, payload)
	})
	return mux
}

func allowReadMethod(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{
		"status": "unavailable",
		"error":  "method not allowed",
	})
	return false
}

func statusWord(ok bool) string {
	if ok {
		return "ok"
	}
	return "unavailable"
}

func writeJSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (t *Tracker) runtimeStartedSnapshot() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.runtimeStarted
}
