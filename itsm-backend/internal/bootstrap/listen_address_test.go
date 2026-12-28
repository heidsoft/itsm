package bootstrap

import "testing"

func TestAPIListenAddress(t *testing.T) {
	for mode, want := range map[string]string{"": ":8090", "true": "127.0.0.1:8090"} {
		t.Setenv("ITSM_LOCAL_ONLY", mode)
		if got := apiListenAddress(8090); got != want {
			t.Errorf("ITSM_LOCAL_ONLY=%q: got %q, want %q", mode, got, want)
		}
	}
}
