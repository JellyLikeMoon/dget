package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/JellyLikeMoon/dget/internal/testutil"
)

func TestClientBearerAuthentication(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{
		Bearer: &testutil.BearerAuth{Username: "alice", Password: "secret", Token: "token-1"},
	})
	client := NewClient(
		fixture.Client(),
		Credentials{Username: "alice", Password: "secret"},
		testLogger(),
	)
	response := authenticatedGET(t, client, fixture.URL()+"/v2/acme/app/manifests/latest")
	_ = response.Body.Close()
	if fixture.TokenRequests() != 1 {
		t.Fatalf("token requests = %d", fixture.TokenRequests())
	}
}

func TestClientAnonymousBearerAuthentication(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{
		Bearer: &testutil.BearerAuth{Token: "anonymous-token"},
	})
	client := NewClient(fixture.Client(), Credentials{}, testLogger())
	response := authenticatedGET(t, client, fixture.URL()+"/v2/acme/app/manifests/latest")
	_ = response.Body.Close()
	if fixture.TokenRequests() != 1 {
		t.Fatalf("token requests = %d", fixture.TokenRequests())
	}
}

func TestClientBasicAuthentication(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{
		Basic: &testutil.BasicAuth{Username: "alice", Password: "secret"},
	})
	client := NewClient(
		fixture.Client(),
		Credentials{Username: "alice", Password: "secret"},
		testLogger(),
	)
	response := authenticatedGET(t, client, fixture.URL()+"/v2/acme/app/manifests/latest")
	_ = response.Body.Close()
}

func TestClientAuthenticationRejectsWrongCredentialsWithoutLeakingThem(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{
		Bearer: &testutil.BearerAuth{Username: "alice", Password: "correct-secret", Token: "token"},
	})
	const wrongPassword = "wrong-password"
	client := NewClient(
		fixture.Client(),
		Credentials{Username: "alice", Password: wrongPassword},
		testLogger(),
	)
	request, _ := http.NewRequest(http.MethodGet, fixture.URL()+"/v2/acme/app/manifests/latest", nil)
	_, err := client.do(context.Background(), request, "repository:acme/app:pull")
	if err == nil {
		t.Fatal("authentication succeeded")
	}
	var registryError *RegistryError
	if !errors.As(err, &registryError) || registryError.StatusCode != http.StatusUnauthorized {
		t.Fatalf("error = %T %v", err, err)
	}
	if strings.Contains(err.Error(), wrongPassword) {
		t.Fatalf("error leaked password: %v", err)
	}
}

func TestTokenResponseAcceptsAccessToken(t *testing.T) {
	fixture := newAuthServer(t, authServerOptions{
		tokenField: "access_token",
	})
	client := NewClient(fixture.server.Client(), Credentials{}, testLogger())
	response := authenticatedGET(t, client, fixture.server.URL+"/v2/acme/app/manifests/latest")
	_ = response.Body.Close()
	if fixture.tokenRequests.Load() != 1 {
		t.Fatalf("token requests = %d", fixture.tokenRequests.Load())
	}
}

func TestTokenCacheReusesUnexpiredBearer(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{
		Bearer: &testutil.BearerAuth{Token: "cached-token"},
	})
	client := NewClient(fixture.Client(), Credentials{}, testLogger())
	for range 2 {
		response := authenticatedGET(t, client, fixture.URL()+"/v2/acme/app/manifests/latest")
		_ = response.Body.Close()
	}
	if fixture.TokenRequests() != 1 {
		t.Fatalf("token requests = %d", fixture.TokenRequests())
	}
}

func TestTokenExpirationFetchesANewToken(t *testing.T) {
	fixture := newAuthServer(t, authServerOptions{
		expiresIn: 1,
	})
	client := NewClient(fixture.server.Client(), Credentials{}, testLogger())
	for range 2 {
		response := authenticatedGET(t, client, fixture.server.URL+"/v2/acme/app/manifests/latest")
		_ = response.Body.Close()
	}
	if fixture.tokenRequests.Load() != 2 {
		t.Fatalf("token requests = %d", fixture.tokenRequests.Load())
	}
}

func TestCachedTokenRefreshesAfter401(t *testing.T) {
	fixture := newAuthServer(t, authServerOptions{
		rejectReusedToken: true,
	})
	client := NewClient(fixture.server.Client(), Credentials{}, testLogger())
	for range 2 {
		response := authenticatedGET(t, client, fixture.server.URL+"/v2/acme/app/manifests/latest")
		_ = response.Body.Close()
	}
	if fixture.tokenRequests.Load() != 2 {
		t.Fatalf("token requests = %d", fixture.tokenRequests.Load())
	}
}

func TestTokenRejectsNonHTTPSRealm(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("WWW-Authenticate", `Bearer realm="http://auth.example/token",service="registry"`)
		writer.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	client := NewClient(server.Client(), Credentials{}, testLogger())
	request, _ := http.NewRequest(http.MethodGet, server.URL+"/v2/acme/app/manifests/latest", nil)
	_, err := client.do(context.Background(), request, "repository:acme/app:pull")
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "https") {
		t.Fatalf("error = %v", err)
	}
}

func TestTokenRejectsBodyLargerThanOneMiB(t *testing.T) {
	fixture := newAuthServer(t, authServerOptions{
		oversizedTokenBody: true,
	})
	client := NewClient(fixture.server.Client(), Credentials{}, testLogger())
	request, _ := http.NewRequest(http.MethodGet, fixture.server.URL+"/v2/acme/app/manifests/latest", nil)
	_, err := client.do(context.Background(), request, "repository:acme/app:pull")
	if err == nil || !strings.Contains(err.Error(), "1048576") {
		t.Fatalf("error = %v", err)
	}
}

type authServerOptions struct {
	tokenField         string
	expiresIn          int64
	rejectReusedToken  bool
	oversizedTokenBody bool
}

type authServerFixture struct {
	server        *httptest.Server
	tokenRequests atomic.Int64
	tokenOneUses  atomic.Int64
	options       authServerOptions
}

func newAuthServer(t *testing.T, options authServerOptions) *authServerFixture {
	t.Helper()
	if options.tokenField == "" {
		options.tokenField = "token"
	}
	if options.expiresIn == 0 {
		options.expiresIn = 300
	}
	fixture := &authServerFixture{options: options}
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/token" {
			call := fixture.tokenRequests.Add(1)
			if options.oversizedTokenBody {
				writer.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(writer, strings.Repeat("x", (1<<20)+1))
				return
			}
			token := fmt.Sprintf("token-%d", call)
			writer.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(
				writer,
				`{"%s":%q,"expires_in":%d}`,
				options.tokenField,
				token,
				options.expiresIn,
			)
			return
		}

		authorization := request.Header.Get("Authorization")
		if authorization == "Bearer token-1" {
			if !options.rejectReusedToken || fixture.tokenOneUses.Add(1) == 1 {
				writer.WriteHeader(http.StatusOK)
				return
			}
		}
		if authorization == "Bearer token-2" {
			writer.WriteHeader(http.StatusOK)
			return
		}
		writer.Header().Set(
			"WWW-Authenticate",
			`Bearer realm="`+server.URL+`/token",service="fixture-registry",scope="repository:acme/app:pull"`,
		)
		writer.WriteHeader(http.StatusUnauthorized)
	}))
	fixture.server = server
	t.Cleanup(server.Close)
	return fixture
}

func authenticatedGET(t *testing.T, client *Client, rawURL string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.do(context.Background(), request, "repository:acme/app:pull")
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
