package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"

	"github.com/jackc/pgx/v5"

	"github.com/farelkdhfi/payrecon/internal/auth"
	"github.com/farelkdhfi/payrecon/internal/logging"
	"github.com/farelkdhfi/payrecon/internal/store"
)

// ErrUnauthorized means the API key is unknown or its client is disabled.
var ErrUnauthorized = errors.New("invalid API key")

// Credentials are what a client needs to use the API and to check events.
type Credentials struct {
	APIKey        string
	SigningSecret logging.Secret
}

// CreateClient registers a client. Its API key cannot be read again later,
// because only the hash is stored.
func (s *Service) CreateClient(ctx context.Context, name, callbackURL string) (store.APIClient, Credentials, error) {
	if name == "" {
		return store.APIClient{}, Credentials{}, errors.New("client name is required")
	}
	if err := validateCallbackURL(callbackURL); err != nil {
		return store.APIClient{}, Credentials{}, err
	}
	key := auth.NewAPIKey()
	client, err := s.queries.CreateAPIClient(ctx, store.CreateAPIClientParams{
		Name: name, KeyHash: auth.HashAPIKey(key), CallbackUrl: callbackURL,
	})
	if err != nil {
		return store.APIClient{}, Credentials{}, fmt.Errorf("create client: %w", err)
	}
	return client, Credentials{APIKey: key, SigningSecret: auth.SigningSecret(s.signingKey, client.ID)}, nil
}

// Authenticate returns the active client that owns the API key.
func (s *Service) Authenticate(ctx context.Context, key string) (store.APIClient, error) {
	client, err := s.queries.GetActiveAPIClientByKeyHash(ctx, auth.HashAPIKey(key))
	if errors.Is(err, pgx.ErrNoRows) {
		return store.APIClient{}, ErrUnauthorized
	}
	if err != nil {
		return store.APIClient{}, fmt.Errorf("find client: %w", err)
	}
	return client, nil
}

// validateCallbackURL requires HTTPS, except on the local machine.
func validateCallbackURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("callback URL is not valid")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	local := host == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return errors.New("callback URL must use https")
	}
	return nil
}
