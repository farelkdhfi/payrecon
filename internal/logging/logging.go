// Package logging builds the application logger and keeps secrets and personal
// data out of its output.
package logging

import (
	"io"
	"log/slog"
	"net/url"
	"strings"
)

const redacted = "[REDACTED]"

// sensitiveKeys are attribute names whose values must never be logged.
// Names are compared in lower case with "-" treated as "_".
var sensitiveKeys = map[string]struct{}{
	"api_key":         {},
	"authorization":   {},
	"customer_email":  {},
	"customer_mobile": {},
	"customer_name":   {},
	"database_url":    {},
	"email":           {},
	"mobile":          {},
	"password":        {},
	"payload":         {},
	"phone":           {},
	"secret":          {},
	"signature":       {},
	"token":           {},
	"x_api_key":       {},
}

// New returns a JSON logger that redacts attributes with sensitive names.
// Redaction works on attribute names, so callers must log individual fields
// and never whole structs or maps that hold sensitive data.
func New(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: redactAttr,
	}))
}

func redactAttr(_ []string, a slog.Attr) slog.Attr {
	key := strings.ReplaceAll(strings.ToLower(a.Key), "-", "_")
	if _, ok := sensitiveKeys[key]; ok {
		return slog.String(a.Key, redacted)
	}
	return a
}

// SafeURL returns the path of u followed by its query parameter names. Every
// value is redacted, because Mayar webhooks carry their token in the query.
func SafeURL(u *url.URL) string {
	query := u.Query()
	if len(query) == 0 {
		if u.RawQuery != "" {
			return u.Path + "?" + redacted
		}
		return u.Path
	}
	for name := range query {
		query[name] = []string{"REDACTED"}
	}
	return u.Path + "?" + query.Encode()
}

// Secret is a string that hides itself from logs and fmt output.
type Secret string

// Reveal returns the underlying value for the code that really needs it.
func (s Secret) Reveal() string { return string(s) }

// String implements fmt.Stringer.
func (Secret) String() string { return redacted }

// GoString implements fmt.GoStringer, which covers the %#v verb.
func (Secret) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText also covers encoding/json, which slog uses for struct values.
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
