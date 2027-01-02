package commandbus

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	_ "github.com/lib/pq"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// Hold the actual renewal mutation until RunOnce stops the heartbeat. A successful
// handler must not be replayed merely because its own cancellation interrupts SQL.
func TestWorkerHeartbeatCompletionRace(t *testing.T) {
	checkHeartbeatCompletion(t, newCommandTestClient)
}

func TestPostgresWorkerHeartbeatCompletionRace(t *testing.T) {
	dsn := os.Getenv("ITSM_HEARTBEAT_TEST_DSN")
	if dsn == "" {
		t.Skip("requires dedicated PostgreSQL heartbeat test database")
	}
	checkHeartbeatCompletion(t, func(t *testing.T) *ent.Client {
		pool, err := sql.Open("postgres", dsn)
		require.NoError(t, err)
		t.Cleanup(func() { _ = pool.Close() })
		var db string
		require.NoError(t, pool.QueryRow("SELECT current_database()").Scan(&db))
		require.Equal(t, "itsm_init_test_heartbeat", db)
		return enttest.NewClient(t, enttest.WithOptions(ent.Driver(entsql.OpenDB("postgres", pool))))
	})
}

func checkHeartbeatCompletion(t *testing.T, open func(*testing.T) *ent.Client) {
	for _, tc := range []struct {
		name    string
		failure error
		want    string
	}{
		{"success", nil, StatusSucceeded},
		{"failure", errors.New("retry later"), StatusPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := open(t)
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd, err := Enqueue(ctx, client, EnqueueRequest{TenantID: 7, CommandType: "race", AggregateType: "ticket", AggregateID: 42, IdempotencyKey: "ticket:42:" + tc.name})
			require.NoError(t, err)
			renewing := make(chan struct{})
			client.OperationalCommand.Use(func(next ent.Mutator) ent.Mutator {
				return ent.MutateFunc(func(c context.Context, m ent.Mutation) (ent.Value, error) {
					u := m.(*ent.OperationalCommandMutation)
					_, expiry := u.LeaseExpiresAt()
					_, status := u.Status()
					if expiry && !status {
						select {
						case <-renewing:
						default:
							close(renewing)
						}
						<-c.Done()
					}
					return next.Mutate(c, m)
				})
			})
			reg := NewRegistry()
			calls := 0
			require.NoError(t, reg.Register("race", func(c context.Context, _ *ent.OperationalCommand) error {
				calls++
				select {
				case <-renewing:
					return tc.failure
				case <-c.Done():
					return c.Err()
				}
			}))
			w := NewWorker(client, reg, zap.NewNop().Sugar(), "first")
			w.leaseTTL = 90 * time.Millisecond
			now := time.Now().Add(time.Second)
			w.now = func() time.Time { return now }
			ok, runErr := w.RunOnce(ctx)
			require.True(t, ok)
			stored, err := client.OperationalCommand.Get(ctx, cmd.ID)
			require.NoError(t, err)
			t.Logf("first run: status=%s err=%v", stored.Status, runErr)
			// Expired lease, but still before the normal two-second retry.
			other := NewWorker(client, reg, zap.NewNop().Sugar(), "second")
			other.now = func() time.Time { return now.Add(time.Second) }
			again, err := other.RunOnce(ctx)
			require.NoError(t, err)
			t.Logf("second run: claimed=%t calls=%d", again, calls)
			require.Equal(t, 1, calls)
			require.False(t, again)
			require.NoError(t, runErr)
			require.Equal(t, tc.want, stored.Status)
			require.Nil(t, stored.LeaseExpiresAt)
			require.Empty(t, stored.LeaseOwner)
			if tc.failure != nil {
				require.Equal(t, tc.failure.Error(), stored.LastError)
			}
		})
	}
}

// A renewal cancelled by the storage layer before the handler returns must
// stop the handler and leave the command available for lease recovery.
func TestWorkerIndependentRenewalCancellation(t *testing.T) {
	client := newCommandTestClient(t)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd, err := Enqueue(ctx, client, EnqueueRequest{TenantID: 7, CommandType: "cancel", AggregateType: "ticket", AggregateID: 42, IdempotencyKey: "cancel:42"})
	require.NoError(t, err)
	client.OperationalCommand.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(c context.Context, m ent.Mutation) (ent.Value, error) {
			u := m.(*ent.OperationalCommandMutation)
			_, expiry := u.LeaseExpiresAt()
			_, status := u.Status()
			if expiry && !status {
				return nil, context.Canceled
			}
			return next.Mutate(c, m)
		})
	})
	reg := NewRegistry()
	require.NoError(t, reg.Register("cancel", func(c context.Context, _ *ent.OperationalCommand) error {
		<-c.Done()
		return nil
	}))
	w := NewWorker(client, reg, zap.NewNop().Sugar(), "first")
	w.leaseTTL = 90 * time.Millisecond
	ok, err := w.RunOnce(ctx)
	require.True(t, ok)
	require.ErrorIs(t, err, context.Canceled)
	stored, err := client.OperationalCommand.Get(ctx, cmd.ID)
	require.NoError(t, err)
	require.Equal(t, StatusProcessing, stored.Status)
	require.Equal(t, "first", stored.LeaseOwner)
	require.Nil(t, stored.CompletedAt)
}
