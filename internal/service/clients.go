package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"

	"github.com/jackc/pgx/v5"

	"github.com/farelkdhfi/payrecon/internal/auth"
	"github.com/farelkdhfi/payrecon/internal/store"
)

// ErrUnauthorized means the API key is unknown or its client is disabled.
var ErrUnauthorized = errors.New("invalid API key")

// CreateClient registers a client and returns its API key. The key cannot be
// read again later, because only its hash is stored.
func (s *Service) CreateClient(ctx context.Context, name, callbackURL string) (client store.APIClient, key string, err error) {
	if name == "" {
		return store.APIClient{}, "", errors.New("client name is required")
	}
	if err := validateCallbackURL(callbackURL); err != nil {
		return store.APIClient{}, "", err
	}
	key = auth.NewAPIKey()
	client, err = s.queries.CreateAPIClient(ctx, store.CreateAPIClientParams{
		Name: name, KeyHash: auth.HashAPIKey(key), CallbackUrl: callbackURL,
	})
	if err != nil {
		return store.APIClient{}, "", fmt.Errorf("create client: %w", err)
	}
	return client, key, nil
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
