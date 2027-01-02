package commandbus

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
)

func TestCommandErrorStorageBoundary(t *testing.T) {
	require.Empty(t, truncateError(nil))
	for _, tt := range []struct{ name, input, want string }{
		{"exact", strings.Repeat("a", 1997) + "错", strings.Repeat("a", 1997) + "错"},
		{"split", strings.Repeat("错", 667), strings.Repeat("错", 666)},
		{"binary", "a\x00b\xffc", "a�b�c"},
		{"ascii", strings.Repeat("x", 2001), strings.Repeat("x", 2000)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := truncateError(errors.New(tt.input))
			require.True(t, utf8.ValidString(got))
			require.Equal(t, tt.want, got)
		})
	}
}

func TestWorkerErrorStorageRetryToDeadLetter(t *testing.T) {
	checkWorkerErrorStorage(t, newCommandTestClient(t))
}

func TestPostgresWorkerErrorStorageRetryToDeadLetter(t *testing.T) {
	dsn := os.Getenv("ITSM_COMMAND_ERROR_PG_DSN")
	if dsn == "" {
		t.Skip("ITSM_COMMAND_ERROR_PG_DSN required for PostgreSQL")
	}
	// RunOnce claims across tenants. Never run this against a shared queue.
	pool, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer pool.Close()
	var db, encoding string
	require.NoError(t, pool.QueryRow("SELECT current_database(), current_setting('server_encoding')").Scan(&db, &encoding))
	require.Equal(t, "itsm_init_test_command_error", db)
	require.Equal(t, "UTF8", encoding)
	client := enttest.NewClient(t, enttest.WithOptions(ent.Driver(entsql.OpenDB("postgres", pool))))
	checkWorkerErrorStorage(t, client)
}

func checkWorkerErrorStorage(t *testing.T, client *ent.Client) {
	t.Helper()
	ctx := context.Background()
	registry := NewRegistry()
	require.NoError(t, registry.Register("storage.fail", func(context.Context, *ent.OperationalCommand) error { return errors.New(strings.Repeat("错", 667)) }))
	cmd, err := Enqueue(ctx, client, EnqueueRequest{TenantID: 9, CommandType: "storage.fail", AggregateType: "notification", AggregateID: 3, IdempotencyKey: "storage:3:" + time.Now().UTC().Format(time.RFC3339Nano), MaxAttempts: 2})
	require.NoError(t, err)
	now := time.Now().Add(time.Second)
	for i, status := range []string{StatusPending, StatusDeadLetter} {
		worker := NewWorker(client, registry, zap.NewNop().Sugar(), status+"-worker")
		worker.now = func() time.Time { return now }
		ok, err := worker.RunOnce(ctx)
		require.NoError(t, err)
		require.True(t, ok)
		stored, err := client.OperationalCommand.Get(ctx, cmd.ID)
		require.NoError(t, err)
		require.Equal(t, status, stored.Status)
		require.Equal(t, i+1, stored.Attempt)
		require.Empty(t, stored.LeaseOwner)
		require.Nil(t, stored.LeaseExpiresAt)
		require.True(t, utf8.ValidString(stored.LastError))
		require.Equal(t, strings.Repeat("错", 666), stored.LastError)
		if i == 0 {
			require.Nil(t, stored.CompletedAt)
			require.True(t, stored.AvailableAt.After(now))
		} else {
			require.NotNil(t, stored.CompletedAt)
		}
		now = stored.AvailableAt.Add(time.Second)
	}
}
