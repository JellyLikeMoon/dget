package registry

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

type Credentials struct {
	Username string
	Password string
}

type Client struct {
	httpClient  *http.Client
	credentials Credentials
	logger      *slog.Logger
	now         func() time.Time

	mu       sync.Mutex
	sessions map[string]authSession
	tokens   map[string]cachedToken
}

type authSession struct {
	authorization string
	expiresAt     time.Time
	tokenKey      string
}

type cachedToken struct {
	value     string
	expiresAt time.Time
}

func NewClient(httpClient *http.Client, credentials Credentials, logger *slog.Logger) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Client{
		httpClient:  httpClient,
		credentials: credentials,
		logger:      logger,
		now:         time.Now,
		sessions:    make(map[string]authSession),
		tokens:      make(map[string]cachedToken),
	}
}

func (c *Client) do(ctx context.Context, request *http.Request, scope string) (*http.Response, error) {
	sessionKey := strings.ToLower(request.URL.Host) + "|" + scope
	session, hasSession := c.loadSession(sessionKey)

	first, err := cloneRequest(request, ctx)
	if err != nil {
		return nil, err
	}
	if hasSession {
		first.Header.Set("Authorization", session.authorization)
	}
	c.logger.Debug(
		"registry request",
		"method", first.Method,
		"url", RedactURL(first.URL.String()),
		"scope", scope,
		"cached_auth", hasSession,
	)
	response, err := c.httpClient.Do(first)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", first.Method, RedactURL(first.URL.String()), err)
	}
	c.logger.Debug(
		"registry response",
		"method", first.Method,
		"url", RedactURL(first.URL.String()),
		"status", response.StatusCode,
	)
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return response, nil
	}
	if response.StatusCode != http.StatusUnauthorized {
		return nil, registryResponseError(first.Method+" "+RedactURL(first.URL.String()), response)
	}

	challengeValues := append([]string(nil), response.Header.Values("Www-Authenticate")...)
	_ = response.Body.Close()
	if hasSession {
		c.invalidateSession(sessionKey, session)
	}
	challenges, err := parseChallenges(challengeValues)
	if err != nil {
		return nil, err
	}
	if len(challenges) == 0 {
		return nil, fmt.Errorf("registry returned HTTP 401 without a WWW-Authenticate challenge")
	}

	authorization, expiresAt, tokenKey, err := c.authorization(
		ctx,
		request.URL.Host,
		scope,
		challenges,
		hasSession,
	)
	if err != nil {
		return nil, err
	}
	c.storeSession(sessionKey, authSession{
		authorization: authorization,
		expiresAt:     expiresAt,
		tokenKey:      tokenKey,
	})

	retry, err := cloneRequest(request, ctx)
	if err != nil {
		return nil, err
	}
	retry.Header.Set("Authorization", authorization)
	c.logger.Debug(
		"registry authentication retry",
		"method", retry.Method,
		"url", RedactURL(retry.URL.String()),
	)
	response, err = c.httpClient.Do(retry)
	if err != nil {
		return nil, fmt.Errorf("%s %s after authentication: %w", retry.Method, RedactURL(retry.URL.String()), err)
	}
	c.logger.Debug(
		"registry response",
		"method", retry.Method,
		"url", RedactURL(retry.URL.String()),
		"status", response.StatusCode,
	)
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return response, nil
	}
	if response.StatusCode == http.StatusUnauthorized {
		c.invalidateSession(sessionKey, authSession{tokenKey: tokenKey})
	}
	return nil, registryResponseError(retry.Method+" "+RedactURL(retry.URL.String()), response)
}

func cloneRequest(request *http.Request, ctx context.Context) (*http.Request, error) {
	cloned := request.Clone(ctx)
	if request.Body == nil || request.Body == http.NoBody {
		return cloned, nil
	}
	if request.GetBody == nil {
		return nil, fmt.Errorf("request body cannot be replayed for authentication")
	}
	body, err := request.GetBody()
	if err != nil {
		return nil, fmt.Errorf("recreate request body: %w", err)
	}
	cloned.Body = body
	return cloned, nil
}

func (c *Client) loadSession(key string) (authSession, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, ok := c.sessions[key]
	if !ok {
		return authSession{}, false
	}
	if !session.expiresAt.IsZero() && !c.now().Before(session.expiresAt) {
		delete(c.sessions, key)
		return authSession{}, false
	}
	return session, true
}

func (c *Client) storeSession(key string, session authSession) {
	c.mu.Lock()
	c.sessions[key] = session
	c.mu.Unlock()
}

func (c *Client) invalidateSession(key string, session authSession) {
	c.mu.Lock()
	delete(c.sessions, key)
	if session.tokenKey != "" {
		delete(c.tokens, session.tokenKey)
	}
	c.mu.Unlock()
}
