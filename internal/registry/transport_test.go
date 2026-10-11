package registry

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewHTTPClientExplicitProxySchemes(t *testing.T) {
	tests := []struct {
		raw, scheme, host string
	}{
		{"http://127.0.0.1:8080", "http", "127.0.0.1:8080"},
		{"https://127.0.0.1:8443", "https", "127.0.0.1:8443"},
		{"socks5://user:secret@127.0.0.1:1080", "socks5", "127.0.0.1:1080"},
		{"socks5h://127.0.0.1:1081", "socks5h", "127.0.0.1:1081"},
		{"127.0.0.1:3128", "http", "127.0.0.1:3128"},
	}

	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			client, info, err := NewHTTPClient(tt.raw)
			if err != nil {
				t.Fatal(err)
			}
			transport, ok := client.Transport.(*http.Transport)
			if !ok {
				t.Fatalf("transport %T", client.Transport)
			}
			request, _ := http.NewRequest(http.MethodGet, "https://registry.example/v2/", nil)
			got, err := transport.Proxy(request)
			if err != nil {
				t.Fatal(err)
			}
			if got.Scheme != tt.scheme || got.Host != tt.host ||
				info.Source != "flag" || info.Scheme != tt.scheme || info.Host != tt.host {
				t.Fatalf("proxy=%v info=%#v", got, info)
			}
			if strings.Contains(fmt.Sprint(info), "secret") {
				t.Fatalf("ProxyInfo leaked credentials: %#v", info)
			}
		})
	}
}

func TestNewHTTPClientRejectsInvalidProxy(t *testing.T) {
	for _, raw := range []string{
		"ftp://127.0.0.1:21",
		"http://",
		"socks5://",
		"://bad",
	} {
		t.Run(raw, func(t *testing.T) {
			if _, _, err := NewHTTPClient(raw); err == nil {
				t.Fatalf("NewHTTPClient(%q) succeeded", raw)
			}
		})
	}
}

func TestNewHTTPClientUsesEnvironmentFallback(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://env-user:env-secret@127.0.0.1:18080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("NO_PROXY", "")

	client, info, err := NewHTTPClient("")
	if err != nil {
		t.Fatal(err)
	}
	transport := client.Transport.(*http.Transport)
	request, _ := http.NewRequest(http.MethodGet, "https://registry.example/v2/", nil)
	got, err := transport.Proxy(request)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Host != "127.0.0.1:18080" || info.Source != "environment" ||
		info.Scheme != "http" || info.Host != "127.0.0.1:18080" {
		t.Fatalf("proxy=%v info=%#v", got, info)
	}
	if strings.Contains(fmt.Sprint(info), "env-secret") {
		t.Fatalf("ProxyInfo leaked credentials: %#v", info)
	}
}

func TestHTTPClientRedirectDropsCredentialsAcrossHosts(t *testing.T) {
	client, _, err := NewHTTPClient("http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	previous, _ := http.NewRequest(http.MethodGet, "https://registry.example/v2/", nil)

	crossHost, _ := http.NewRequest(http.MethodGet, "https://cdn.example/layer", nil)
	setSensitiveHeaders(crossHost.Header)
	if err := client.CheckRedirect(crossHost, []*http.Request{previous}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if crossHost.Header.Get(name) != "" {
			t.Fatalf("%s survived a cross-host redirect", name)
		}
	}

	sameHost, _ := http.NewRequest(http.MethodGet, "https://registry.example/other", nil)
	setSensitiveHeaders(sameHost.Header)
	if err := client.CheckRedirect(sameHost, []*http.Request{previous}); err != nil {
		t.Fatal(err)
	}
	if sameHost.Header.Get("Authorization") != "Bearer registry-token" {
		t.Fatal("same-host Authorization was removed")
	}
}

func TestHTTPAndHTTPSConnectProxiesCarryRegistryTraffic(t *testing.T) {
	registryServer := newTLSRegistryServer(t)
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			proxyServer, targets := newConnectProxy(t, scheme == "https", registryServer.Listener.Addr().String())
			client, _, err := NewHTTPClient(scheme + "://" + proxyServer.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			transport := client.Transport.(*http.Transport)
			transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // Test-only certificates.
			client.Timeout = 5 * time.Second
			t.Cleanup(transport.CloseIdleConnections)

			response, err := client.Get("https://registry.invalid/v2/")
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("status = %d", response.StatusCode)
			}
			select {
			case target := <-targets:
				if target != "registry.invalid:443" {
					t.Fatalf("CONNECT target = %q", target)
				}
			case <-time.After(time.Second):
				t.Fatal("proxy did not observe CONNECT")
			}
		})
	}
}

func TestSOCKS5AndSOCKS5HProxiesCarryRegistryTraffic(t *testing.T) {
	registryServer := newTLSRegistryServer(t)
	tests := []struct {
		scheme, targetURL, wantTarget string
	}{
		{"socks5", "https://127.0.0.1:1/v2/", "127.0.0.1:1"},
		{"socks5h", "https://registry.invalid/v2/", "registry.invalid:443"},
	}

	for _, tt := range tests {
		t.Run(tt.scheme, func(t *testing.T) {
			proxyAddress, targets := newSOCKS5Proxy(t, registryServer.Listener.Addr().String())
			client, _, err := NewHTTPClient(tt.scheme + "://" + proxyAddress)
			if err != nil {
				t.Fatal(err)
			}
			transport := client.Transport.(*http.Transport)
			transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // Test-only certificates.
			client.Timeout = 5 * time.Second
			t.Cleanup(transport.CloseIdleConnections)

			response, err := client.Get(tt.targetURL)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("status = %d", response.StatusCode)
			}
			select {
			case target := <-targets:
				if target != tt.wantTarget {
					t.Fatalf("SOCKS target = %q, want %q", target, tt.wantTarget)
				}
			case <-time.After(time.Second):
				t.Fatal("proxy did not observe SOCKS CONNECT")
			}
		})
	}
}

func newTLSRegistryServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server
}

func newConnectProxy(t *testing.T, useTLS bool, upstreamAddress string) (*httptest.Server, <-chan string) {
	t.Helper()
	targets := make(chan string, 4)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		targets <- r.Host
		upstream, err := net.Dial("tcp", upstreamAddress)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
			return
		}
		downstream, buffered, err := hijacker.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		if err := buffered.Flush(); err != nil {
			_ = downstream.Close()
			_ = upstream.Close()
			return
		}
		go copyTunnel(upstream, buffered)
		go copyTunnel(downstream, upstream)
	})

	var server *httptest.Server
	if useTLS {
		server = httptest.NewTLSServer(handler)
	} else {
		server = httptest.NewServer(handler)
	}
	t.Cleanup(server.Close)
	return server, targets
}

func newSOCKS5Proxy(t *testing.T, upstreamAddress string) (string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	targets := make(chan string, 4)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
	})

	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go handleSOCKS5Connection(ctx, connection, upstreamAddress, targets)
		}
	}()
	return listener.Addr().String(), targets
}

func handleSOCKS5Connection(ctx context.Context, connection net.Conn, upstreamAddress string, targets chan<- string) {
	defer connection.Close()
	reader := bufio.NewReader(connection)
	header := make([]byte, 2)
	if _, err := io.ReadFull(reader, header); err != nil || header[0] != 5 {
		return
	}
	methods := make([]byte, int(header[1]))
	if _, err := io.ReadFull(reader, methods); err != nil {
		return
	}
	if _, err := connection.Write([]byte{5, 0}); err != nil {
		return
	}

	requestHeader := make([]byte, 4)
	if _, err := io.ReadFull(reader, requestHeader); err != nil ||
		requestHeader[0] != 5 || requestHeader[1] != 1 {
		return
	}
	host, err := readSOCKSHost(reader, requestHeader[3])
	if err != nil {
		return
	}
	portBytes := make([]byte, 2)
	if _, err := io.ReadFull(reader, portBytes); err != nil {
		return
	}
	target := fmt.Sprintf("%s:%d", host, int(portBytes[0])<<8|int(portBytes[1]))
	select {
	case targets <- target:
	case <-ctx.Done():
		return
	}

	upstream, err := net.Dial("tcp", upstreamAddress)
	if err != nil {
		_, _ = connection.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	if _, err := connection.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}

	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		_, _ = io.Copy(upstream, reader)
	}()
	go func() {
		defer wait.Done()
		_, _ = io.Copy(connection, upstream)
	}()
	wait.Wait()
}

func readSOCKSHost(reader *bufio.Reader, addressType byte) (string, error) {
	switch addressType {
	case 1:
		value := make([]byte, net.IPv4len)
		if _, err := io.ReadFull(reader, value); err != nil {
			return "", err
		}
		return net.IP(value).String(), nil
	case 3:
		length, err := reader.ReadByte()
		if err != nil {
			return "", err
		}
		value := make([]byte, int(length))
		if _, err := io.ReadFull(reader, value); err != nil {
			return "", err
		}
		return string(value), nil
	case 4:
		value := make([]byte, net.IPv6len)
		if _, err := io.ReadFull(reader, value); err != nil {
			return "", err
		}
		return net.IP(value).String(), nil
	default:
		return "", fmt.Errorf("unsupported SOCKS address type %d", addressType)
	}
}

func copyTunnel(destination net.Conn, source io.Reader) {
	_, _ = io.Copy(destination, source)
	_ = destination.Close()
}

func setSensitiveHeaders(header http.Header) {
	header.Set("Authorization", "Bearer registry-token")
	header.Set("Cookie", "session=secret")
	header.Set("Proxy-Authorization", "Basic proxy-secret")
}
