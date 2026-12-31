package workerhealth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func readyTracker(clock *fakeClock) (*Tracker, *TaskHandle) {
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	task := tracker.RegisterTask("command-worker", TaskOptions{MaxSilence: 45 * time.Second})
	tracker.AddDependency("database", func(context.Context) error { return nil })
	tracker.AddDependency("redis", func(context.Context) error { return nil })
	tracker.ProbeDependencies(context.Background())
	return tracker, task
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "响应体必须是 JSON: %s", rec.Body.String())
	return body
}

func TestHealthzReturnsOKWhenLive(t *testing.T) {
	clock := newFakeClock()
	tracker, _ := readyTracker(clock)
	handler := NewHandler(tracker)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
	body := decodeBody(t, rec)
	require.Equal(t, "ok", body["status"])
	require.Equal(t, true, body["live"])
	require.Equal(t, "worker", body["mode"])
	require.Equal(t, true, body["runtimeStarted"])
}

func TestHealthzReturns503WhenTaskPanicked(t *testing.T) {
	clock := newFakeClock()
	tracker, task := readyTracker(clock)
	task.Fail(errors.New("panic: consumption loop exploded"))
	handler := NewHandler(tracker)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	body := decodeBody(t, rec)
	require.Equal(t, "unavailable", body["status"])
	require.Equal(t, false, body["live"])
	reasons, _ := body["reasons"].([]interface{})
	require.NotEmpty(t, reasons)
	require.Contains(t, strings.Join(anyStrings(reasons), ";"), "task command-worker failed")
}

func TestReadyzReturns200WithTruthfulSnapshot(t *testing.T) {
	clock := newFakeClock()
	tracker, _ := readyTracker(clock)
	handler := NewHandler(tracker)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	body := decodeBody(t, rec)
	require.Equal(t, "ok", body["status"])
	require.Equal(t, true, body["ready"])
	require.Equal(t, true, body["live"])

	tasks, ok := body["tasks"].([]interface{})
	require.True(t, ok)
	require.Len(t, tasks, 1)
	first, ok := tasks[0].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "command-worker", first["name"])
	require.Equal(t, "running", first["state"])

	deps, ok := body["dependencies"].([]interface{})
	require.True(t, ok)
	require.Len(t, deps, 2)
	dep := deps[0].(map[string]interface{})
	require.Equal(t, "database", dep["name"])
	require.Equal(t, true, dep["ok"])
}

func TestReadyzReturns503WhenDependencyDown(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	tracker.RegisterTask("command-worker", TaskOptions{MaxSilence: 45 * time.Second})
	dbErr := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	tracker.AddDependency("database", func(context.Context) error { return dbErr })
	tracker.AddDependency("redis", func(context.Context) error { return nil })
	tracker.ProbeDependencies(context.Background())

	handler := NewHandler(tracker)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	body := decodeBody(t, rec)
	require.Equal(t, false, body["ready"])
	require.Equal(t, true, body["live"], "依赖不可用不应误报 liveness 失败")
	reasons, _ := body["reasons"].([]interface{})
	require.Contains(t, strings.Join(anyStrings(reasons), ";"), "dependency database is unhealthy")
}

func TestReadyzReturns503WhenConsumerLoopHeartbeatStale(t *testing.T) {
	clock := newFakeClock()
	tracker, _ := readyTracker(clock)
	clock.Advance(46 * time.Second)

	handler := NewHandler(tracker)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	body := decodeBody(t, rec)
	require.Equal(t, false, body["ready"])
	require.Equal(t, true, body["live"])
	reasons, _ := body["reasons"].([]interface{})
	require.Contains(t, strings.Join(anyStrings(reasons), ";"), "heartbeat is stale")
}

func TestDependenciesEndpointSeparatesDependencyHealth(t *testing.T) {
	clock := newFakeClock()
	tracker := newTestTracker(clock)
	tracker.MarkRuntimeStarted()
	tracker.RegisterTask("command-worker", TaskOptions{})
	tracker.AddDependency("database", func(context.Context) error { return nil })
	tracker.AddDependency("redis", func(context.Context) error { return errors.New("NOAUTH") })
	tracker.ProbeDependencies(context.Background())

	handler := NewHandler(tracker)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz/dependencies", nil))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	body := decodeBody(t, rec)
	require.Equal(t, false, body["ok"])
	deps, ok := body["dependencies"].([]interface{})
	require.True(t, ok)
	require.Len(t, deps, 2)
	require.Equal(t, "database", deps[0].(map[string]interface{})["name"])
	require.Equal(t, true, deps[0].(map[string]interface{})["ok"])
	require.Equal(t, "redis", deps[1].(map[string]interface{})["name"])
	require.Equal(t, false, deps[1].(map[string]interface{})["ok"])
}

func TestHealthHandlerRejectsNonReadMethod(t *testing.T) {
	clock := newFakeClock()
	tracker, _ := readyTracker(clock)
	handler := NewHandler(tracker)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/healthz", nil))

	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	require.Equal(t, "GET, HEAD", rec.Header().Get("Allow"))
}

func anyStrings(items []interface{}) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
