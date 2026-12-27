package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNewAPIKeyIsUnique(t *testing.T) {
	a, b := NewAPIKey(), NewAPIKey()
	if a == b || !strings.HasPrefix(a, "prk_") || len(a) < 50 {
		t.Errorf("unexpected keys %q and %q", a, b)
	}
}

func TestSigningSecretDiffersPerClient(t *testing.T) {
	a, b := SigningSecret("key", uuid.New()), SigningSecret("key", uuid.New())
	if a == b {
		t.Error("two clients share a secret")
	}
}

// The expected value comes from an independent tool, so receivers in other
// languages can use it to test their own check:
//
//	printf '1700000000.{"id":"1"}' | openssl dgst -sha256 -hmac secret
func TestSignKnownValue(t *testing.T) {
	const want = "v1=086f6aff7bd084c98679825129c5a64dbad88c760016d6d2c0fb123f27951d54"
	if got := Sign("secret", time.Unix(1700000000, 0), []byte(`{"id":"1"}`)); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
