package registry

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type ProxyInfo struct {
	Source string
	Scheme string
	Host   string
}

func NewHTTPClient(rawProxy string) (*http.Client, ProxyInfo, error) {
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, ProxyInfo{}, fmt.Errorf("default HTTP transport has unexpected type %T", http.DefaultTransport)
	}
	transport := defaultTransport.Clone()
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 16
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSHandshakeTimeout = 10 * time.Second
	transport.ResponseHeaderTimeout = 30 * time.Second
	transport.ExpectContinueTimeout = time.Second
	transport.ForceAttemptHTTP2 = true

	var info ProxyInfo
	if rawProxy != "" {
		proxyURL, err := parseProxyURL(rawProxy)
		if err != nil {
			return nil, ProxyInfo{}, err
		}
		transport.Proxy = http.ProxyURL(proxyURL)
		info = proxyInfo("flag", proxyURL)
	} else {
		transport.Proxy = http.ProxyFromEnvironment
		var err error
		info, err = environmentProxyInfo()
		if err != nil {
			return nil, ProxyInfo{}, err
		}
	}

	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			if len(via) == 0 {
				return nil
			}
			previous := via[len(via)-1]
			if !strings.EqualFold(request.URL.Host, previous.URL.Host) {
				request.Header.Del("Authorization")
				request.Header.Del("Cookie")
				request.Header.Del("Proxy-Authorization")
			}
			return nil
		},
	}
	return client, info, nil
}

func parseProxyURL(raw string) (*url.URL, error) {
	value := raw
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}
	proxyURL, err := url.Parse(value)
	if err != nil {
		return nil, fmt.Errorf("parse proxy URL: %w", err)
	}
	proxyURL.Scheme = strings.ToLower(proxyURL.Scheme)
	switch proxyURL.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q", proxyURL.Scheme)
	}
	if proxyURL.Host == "" || proxyURL.Hostname() == "" {
		return nil, fmt.Errorf("proxy URL must include a host")
	}
	if proxyURL.Path != "" && proxyURL.Path != "/" {
		return nil, fmt.Errorf("proxy URL must not include a path")
	}
	if proxyURL.RawQuery != "" || proxyURL.Fragment != "" {
		return nil, fmt.Errorf("proxy URL must not include a query or fragment")
	}
	return proxyURL, nil
}

func environmentProxyInfo() (ProxyInfo, error) {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		value, exists := os.LookupEnv(name)
		if !exists || value == "" {
			continue
		}
		proxyURL, err := parseProxyURL(value)
		if err != nil {
			return ProxyInfo{}, fmt.Errorf("invalid %s: %w", name, err)
		}
		return proxyInfo("environment", proxyURL), nil
	}
	return ProxyInfo{Source: "direct"}, nil
}

func proxyInfo(source string, proxyURL *url.URL) ProxyInfo {
	return ProxyInfo{
		Source: source,
		Scheme: proxyURL.Scheme,
		Host:   proxyURL.Host,
	}
}
