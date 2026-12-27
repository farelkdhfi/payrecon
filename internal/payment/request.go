package payment

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DefaultLifetime applies when a request has no expires_at.
	DefaultLifetime = 24 * time.Hour
	minLifetime     = 5 * time.Minute
	maxLifetime     = 30 * 24 * time.Hour
)

var mobilePattern = regexp.MustCompile(`^\+?[0-9]{8,15}$`)

// Request is a client's request to create a payment.
type Request struct {
	Reference   string     `json:"reference"`
	AmountIDR   int64      `json:"amount_idr"`
	Description string     `json:"description"`
	Customer    Customer   `json:"customer"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

// Customer is the person who pays. Mayar requires all three fields.
type Customer struct {
	Name   string `json:"name"`
	Email  string `json:"email"`
	Mobile string `json:"mobile"`
}

// ValidationError lists every invalid field with a message.
type ValidationError map[string]string

func (e ValidationError) Error() string {
	return fmt.Sprintf("%d invalid fields", len(e))
}

// Validate returns a ValidationError when a field is invalid.
func (r Request) Validate(now time.Time) error {
	errs := ValidationError{}
	text := func(field, value string, limit int) {
		if strings.TrimSpace(value) == "" {
			errs[field] = "is required"
		} else if utf8.RuneCountInString(value) > limit {
			errs[field] = fmt.Sprintf("must be at most %d characters", limit)
		}
	}
	text("reference", r.Reference, 100)
	text("description", r.Description, 255)
	text("customer.name", r.Customer.Name, 100)

	if r.AmountIDR <= 0 {
		errs["amount_idr"] = "must be a positive whole number of rupiah"
	}
	if addr, err := mail.ParseAddress(r.Customer.Email); err != nil || addr.Address != r.Customer.Email {
		errs["customer.email"] = "must be an email address"
	}
	if !mobilePattern.MatchString(r.Customer.Mobile) {
		errs["customer.mobile"] = "must have 8 to 15 digits, with an optional leading +"
	}
	if r.ExpiresAt != nil {
		if left := r.ExpiresAt.Sub(now); left < minLifetime || left > maxLifetime {
			errs["expires_at"] = "must be between 5 minutes and 30 days from now"
		}
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

// Hash identifies the content of a request. It is taken from the decoded
// values, so whitespace and field order in the original JSON do not matter.
func (r Request) Hash() ([]byte, error) {
	if r.ExpiresAt != nil {
		utc := r.ExpiresAt.UTC()
		r.ExpiresAt = &utc
	}
	data, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}
