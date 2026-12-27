package auth

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"itsm-backend/common"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type atomicIDP struct{}

func (atomicIDP) RoundTrip(r *http.Request) (*http.Response, error) {
	var data string
	switch r.URL.Path {
	case "/atomic/token":
		data = `{"access_token":"fixture","token_type":"Bearer"}`
	case "/atomic/userinfo":
		data = `{"sub":"atomic","email":"atomic@example.com","email_verified":true}`
	default:
		return nil, fmt.Errorf("unexpected endpoint %s", r.URL.Path)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(data))}, nil
}

func TestSSOAtomicCallback(t *testing.T) {
	for _, scenario := range []string{"active", "suspended", "expired", "deleted", "pastDeadline", "bindingFailure", "existingFailure", "inactiveUser", "existing"} {
		t.Run(scenario, func(t *testing.T) {
			f := newSSOFixture(t)
			defer f.client.Close()
			provider := f.createProvider(t, "atomic", true, "agent")
			require.NoError(t, provider.Update().SetClientSecretEncrypted("").Exec(f.ctx))
			f.service.oidc.httpClient.Transport = atomicIDP{}
			start, err := f.service.Initiate(f.ctx, "atomic", "", 0, 0)
			require.NoError(t, err)
			// Change eligibility after initiation, before the callback.
			if scenario == "existingFailure" || scenario == "inactiveUser" || scenario == "existing" {
				require.NoError(t, f.client.User.Create().SetUsername("legacy").SetEmail("atomic@example.com").SetName("Legacy").SetPasswordHash("unused").SetTenantID(f.tenant.ID).SetActive(scenario != "inactiveUser").Exec(f.ctx))
			}
			before := f.client.User.Query().CountX(f.ctx)
			switch scenario {
			case "suspended", "expired", "deleted":
				require.NoError(t, f.tenant.Update().SetStatus(scenario).Exec(f.ctx))
			case "pastDeadline":
				require.NoError(t, f.tenant.Update().SetExpiresAt(time.Now().Add(-time.Hour)).Exec(f.ctx))
			case "bindingFailure", "existingFailure":
				tx, err := f.client.Tx(f.ctx)
				require.NoError(t, err)
				_, err = tx.ExecContext(f.ctx, "CREATE TRIGGER reject_binding BEFORE INSERT ON sso_identities BEGIN SELECT RAISE(ABORT, 'binding failed'); END")
				require.NoError(t, err)
				require.NoError(t, tx.Commit())
			}
			router := gin.New()
			router.POST("/api/v1/auth/sso/callback", (&Handler{sso: f.service}).SSOCallback)
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sso/callback?provider=atomic", strings.NewReader(fmt.Sprintf(`{"code":"fixture","state":%q}`, start.State)))
			r.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(w, r)
			var res struct {
				Code int `json:"code"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
			users, bindings := f.client.User.Query().CountX(f.ctx), f.client.SSOIdentity.Query().CountX(f.ctx)
			cookies := len(w.Header().Values("Set-Cookie"))
			t.Logf("http=%d code=%d cookies=%d users=%d bindings=%d", w.Code, res.Code, cookies, users, bindings)
			if scenario == "active" || scenario == "existing" {
				require.Equal(t, 200, w.Code)
				require.Equal(t, common.SuccessCode, res.Code)
				require.Equal(t, 2, cookies)
				require.Equal(t, 1, users)
				require.Equal(t, 1, bindings)
				return
			}
			require.Equal(t, 401, w.Code)
			require.Equal(t, common.AuthFailedCode, res.Code)
			require.Zero(t, cookies)
			require.Equal(t, before, users)
			require.Zero(t, bindings)
		})
	}
}
