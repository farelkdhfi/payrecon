package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/farelkdhfi/payrecon/internal/logging"
)

// SigningSecret derives the secret that signs events for one client. Every
// client gets its own, and none has to be stored in the database.
func SigningSecret(key logging.Secret, clientID uuid.UUID) logging.Secret {
	mac := hmac.New(sha256.New, []byte(key.Reveal()))
	mac.Write([]byte("callback-signing:" + clientID.String()))
	return logging.Secret(hex.EncodeToString(mac.Sum(nil)))
}

// Sign returns the signature header of an event. It covers the time as well,
// so a receiver can refuse old requests that somebody recorded.
func Sign(secret logging.Secret, at time.Time, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret.Reveal()))
	mac.Write([]byte(strconv.FormatInt(at.Unix(), 10) + "."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}
