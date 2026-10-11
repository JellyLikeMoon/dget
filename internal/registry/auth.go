package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	maxTokenBody    = 1 << 20
	tokenClockSkew  = 10 * time.Second
	defaultTokenTTL = 60 * time.Second
)

type tokenResponse struct {
	Token       string    `json:"token"`
	AccessToken string    `json:"access_token"`
	ExpiresIn   int64     `json:"expires_in"`
	IssuedAt    time.Time `json:"issued_at"`
}

func (c *Client) authorization(
	ctx context.Context,
	registryHost string,
	scope string,
	challenges []Challenge,
	forceRefresh bool,
) (authorization string, expiresAt time.Time, tokenKey string, err error) {
	for _, challenge := range challenges {
		if challenge.Scheme != "bearer" {
			continue
		}
		token, expiry, key, tokenErr := c.bearerToken(
			ctx,
			registryHost,
			scope,
			challenge,
			forceRefresh,
		)
		if tokenErr != nil {
			return "", time.Time{}, "", tokenErr
		}
		return "Bearer " + token, expiry, key, nil
	}

	for _, challenge := range challenges {
		if challenge.Scheme != "basic" {
			continue
		}
		if c.credentials.Username == "" || c.credentials.Password == "" {
			return "", time.Time{}, "", fmt.Errorf("registry requires Basic authentication; provide both --username and --password")
		}
		request, _ := http.NewRequest(http.MethodGet, "https://credentials.invalid", nil)
		request.SetBasicAuth(c.credentials.Username, c.credentials.Password)
		return request.Header.Get("Authorization"), time.Time{}, "", nil
	}
	return "", time.Time{}, "", fmt.Errorf("registry offered no supported Bearer or Basic authentication challenge")
}

func (c *Client) bearerToken(
	ctx context.Context,
	registryHost string,
	scope string,
	challenge Challenge,
	forceRefresh bool,
) (string, time.Time, string, error) {
	realm, err := secureTokenRealm(challenge.Parameters["realm"])
	if err != nil {
		return "", time.Time{}, "", err
	}
	service := challenge.Parameters["service"]
	if challengeScope := challenge.Parameters["scope"]; challengeScope != "" {
		scope = challengeScope
	}
	key := tokenCacheKey(
		registryHost,
		realm,
		service,
		scope,
		c.credentials.Username,
	)
	if !forceRefresh {
		if token, ok := c.loadToken(key); ok {
			return token.value, token.expiresAt, key, nil
		}
	}

	token, expiry, err := c.fetchBearerToken(ctx, realm, service, scope)
	if err != nil {
		return "", time.Time{}, "", err
	}
	c.mu.Lock()
	c.tokens[key] = cachedToken{value: token, expiresAt: expiry}
	c.mu.Unlock()
	return token, expiry, key, nil
}

func (c *Client) fetchBearerToken(
	ctx context.Context,
	realm *url.URL,
	service string,
	scope string,
) (string, time.Time, error) {
	tokenURL := *realm
	query := tokenURL.Query()
	if service != "" {
		query.Set("service", service)
	}
	if scope != "" {
		query.Set("scope", scope)
	}
	tokenURL.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL.String(), nil)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("create registry token request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	if c.credentials.Username != "" || c.credentials.Password != "" {
		request.SetBasicAuth(c.credentials.Username, c.credentials.Password)
	}

	tokenClient := *c.httpClient
	previousRedirectPolicy := tokenClient.CheckRedirect
	tokenClient.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if !strings.EqualFold(next.URL.Host, realm.Host) {
			return fmt.Errorf("registry token redirect changed host from %s to %s", realm.Host, next.URL.Host)
		}
		if previousRedirectPolicy != nil {
			return previousRedirectPolicy(next, via)
		}
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		return nil
	}
	c.logger.Debug("registry token request", "url", RedactURL(tokenURL.String()))
	response, err := tokenClient.Do(request)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("request registry token from %s: %w", RedactURL(tokenURL.String()), err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", time.Time{}, registryResponseError("request registry token", response)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxTokenBody+1))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read registry token response: %w", err)
	}
	if len(body) > maxTokenBody {
		return "", time.Time{}, fmt.Errorf("registry token response exceeds %d bytes", maxTokenBody)
	}

	var payload tokenResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", time.Time{}, fmt.Errorf("decode registry token response: %w", err)
	}
	token := payload.Token
	if token == "" {
		token = payload.AccessToken
	}
	if token == "" {
		return "", time.Time{}, fmt.Errorf("registry token response contains neither token nor access_token")
	}

	issuedAt := payload.IssuedAt
	if issuedAt.IsZero() {
		issuedAt = c.now()
	}
	ttl := defaultTokenTTL
	if payload.ExpiresIn > 0 {
		ttl = time.Duration(payload.ExpiresIn) * time.Second
	}
	expiresAt := issuedAt.Add(ttl - tokenClockSkew)
	if ttl <= tokenClockSkew {
		expiresAt = c.now()
	}
	return token, expiresAt, nil
}

func (c *Client) loadToken(key string) (cachedToken, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	token, ok := c.tokens[key]
	if !ok {
		return cachedToken{}, false
	}
	if !c.now().Before(token.expiresAt) {
		delete(c.tokens, key)
		return cachedToken{}, false
	}
	return token, true
}

func secureTokenRealm(raw string) (*url.URL, error) {
	realm, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse registry token realm: %w", err)
	}
	if !strings.EqualFold(realm.Scheme, "https") {
		return nil, fmt.Errorf("registry token realm must use HTTPS")
	}
	if realm.Host == "" || realm.Hostname() == "" {
		return nil, fmt.Errorf("registry token realm must include a host")
	}
	if realm.User != nil {
		return nil, fmt.Errorf("registry token realm must not include user information")
	}
	realm.Fragment = ""
	return realm, nil
}

func tokenCacheKey(registryHost string, realm *url.URL, service, scope, username string) string {
	safeRealm := *realm
	safeRealm.User = nil
	return strings.Join([]string{
		strings.ToLower(registryHost),
		safeRealm.String(),
		service,
		scope,
		username,
	}, "\x00")
}
