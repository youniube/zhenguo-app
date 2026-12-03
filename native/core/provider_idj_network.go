package core

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

var idjDomainPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)

func idjDomain(raw string) bool {
	if len(raw) > 253 || !idjDomainPattern.MatchString(raw) {
		return false
	}
	tld := raw[strings.LastIndexByte(raw, '.')+1:]
	if tld[0] < 'a' || tld[0] > 'z' {
		return false
	}
	switch tld {
	case "localhost", "local", "internal", "lan", "home":
		return false
	}
	_, err := netip.ParseAddr(raw)
	return err != nil
}

func idjHTTPS(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 16384 || u.Scheme != "https" || u.User != nil ||
		(u.Port() != "" && u.Port() != "443") || !idjDomain(strings.ToLower(u.Hostname())) {
		return nil, false
	}
	return u, true
}

func idjAllowed(u *url.URL, domains []string) bool {
	if u == nil {
		return false
	}
	if _, ok := idjHTTPS(u.String()); !ok {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, entry := range domains {
		if suffix, wildcard := strings.CutPrefix(entry, "*."); wildcard {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
		} else if host == entry {
			return true
		}
	}
	return false
}

func idjPublicTransport() *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil || !idjDomain(strings.ToLower(host)) || port != "443" {
				return nil, errors.New("i短剧插件只能连接公网 HTTPS 域名")
			}
			addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host+".")
			if err != nil {
				return nil, err
			}
			values := make([]string, 0, len(addresses))
			for _, address := range addresses {
				values = append(values, address.String())
			}
			if err := validateCDNAddresses(values); err != nil {
				return nil, err
			}
			dialer := net.Dialer{Timeout: 4 * time.Second}
			var lastErr error
			for _, ip := range values {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
		ForceAttemptHTTP2:      true,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    8 * time.Second,
		ResponseHeaderTimeout:  18 * time.Second,
		MaxIdleConns:           24,
		MaxIdleConnsPerHost:    3,
		IdleConnTimeout:        45 * time.Second,
		MaxResponseHeaderBytes: 128 << 10,
	}
}

func idjRedirect(allow func(*url.URL) bool) func(*http.Request, []*http.Request) error {
	return func(request *http.Request, via []*http.Request) error {
		if len(via) == 0 || len(via) >= 8 || !allow(request.URL) {
			return errors.New("插件请求重定向超出授权域名")
		}
		if providerMediaOrigin(request.URL) != providerMediaOrigin(via[len(via)-1].URL) {
			if request.Body != nil {
				return errors.New("插件请求不能将请求体转发至另一域名")
			}
			for key := range request.Header {
				switch key {
				case "User-Agent", "Accept", "Accept-Language", "Range":
				default:
					request.Header.Del(key)
				}
			}
		}
		return nil
	}
}

func idjDownload(ctx context.Context, transport http.RoundTripper, address *url.URL, limit int64) ([]byte, error) {
	origin := providerMediaOrigin(address)
	allow := func(u *url.URL) bool {
		_, valid := idjHTTPS(u.String())
		return valid && providerMediaOrigin(u) == origin
	}
	client := &http.Client{Transport: transport, CheckRedirect: idjRedirect(allow), Timeout: 25 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json, application/octet-stream")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("订阅请求返回 HTTP %d", response.StatusCode)
	}
	return idjRead(response.Body, limit)
}

func idjRead(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = errors.New("i短剧插件响应超出大小限制")
	}
	return data, err
}

type idjRequest struct {
	URL          string            `json:"url"`
	Method       string            `json:"method"`
	Headers      map[string]string `json:"headers"`
	Body         json.RawMessage   `json:"body"`
	BodyType     string            `json:"bodyType"`
	ResponseType string            `json:"responseType"`
	Redirect     string            `json:"redirect"`
	Timeout      int               `json:"timeout"`
	Cloudflare   string            `json:"cloudflare"`
}

type idjMediaAccess struct {
	transport http.RoundTripper
	domains   []string
	jar       *cookiejar.Jar
}

func (scope *idjMediaAccess) allow(u *url.URL) bool {
	return idjAllowed(u, scope.domains)
}

func (scope *idjMediaAccess) client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: scope.transport, Jar: scope.jar, CheckRedirect: idjRedirect(scope.allow), Timeout: timeout}
}

func (call *idjHostCall) request(ctx context.Context, input json.RawMessage) (any, error) {
	var opt idjRequest
	if err := json.Unmarshal(input, &opt); err != nil {
		return nil, errors.New("E_PARSE|插件请求参数无效")
	}
	if call.requests >= 40 {
		return nil, errors.New("E_RATE_LIMIT|本次插件操作发出的请求过多")
	}
	address, _ := idjHTTPS(opt.URL)
	scope := idjMediaAccess{transport: call.transport, domains: call.plugin.Manifest.Permissions.HTTP, jar: call.plugin.jar}
	if !scope.allow(address) {
		return nil, errors.New("E_PERMISSION|插件请求域名超出清单权限")
	}
	method := strings.ToUpper(firstNonEmpty(opt.Method, "GET"))
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
	default:
		return nil, errors.New("E_PERMISSION|插件请求方法不受支持")
	}
	var body []byte
	var err error
	if len(opt.Body) > 0 && string(opt.Body) != "null" {
		if opt.BodyType == "json" && opt.Body[0] != '"' {
			body = opt.Body
		} else {
			var value string
			err = json.Unmarshal(opt.Body, &value)
			body = []byte(value)
			if err == nil && opt.BodyType == "base64" {
				body, err = idjDecode(value, "base64")
			}
		}
		if err != nil || len(body) > 1<<20 {
			return nil, errors.New("E_PARSE|插件请求体无效")
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, address.String(), bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("E_PARSE|插件请求无效")
	}
	request.Header.Set("User-Agent", userAgent)
	if opt.BodyType == "json" {
		request.Header.Set("Content-Type", "application/json")
	}
	for key, value := range idjHeaders(opt.Headers) {
		request.Header[key] = value
	}
	timeout := 15 * time.Second
	if opt.Timeout > 0 {
		timeout = time.Duration(min(opt.Timeout, 25000)) * time.Millisecond
	}
	client := scope.client(timeout)
	if opt.Redirect == "manual" {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	call.requests++
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("E_NETWORK|站源请求失败：%w", publicError(err))
	}
	defer response.Body.Close()
	if opt.Cloudflare == "auto" && (response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusServiceUnavailable) &&
		response.Header.Get("Cf-Mitigated") == "challenge" {
		return nil, errors.New("E_CF_REQUIRED|站点要求浏览器验证")
	}
	data, err := idjRead(response.Body, 2<<20)
	if err != nil {
		return nil, err
	}
	var decoded any = string(data)
	switch opt.ResponseType {
	case "base64":
		decoded = base64.StdEncoding.EncodeToString(data)
	case "json":
		if err := json.Unmarshal(data, &decoded); err != nil {
			return nil, errors.New("E_PARSE|站点未返回有效 JSON")
		}
	}
	headers := map[string]string{}
	for key, values := range response.Header {
		if !strings.EqualFold(key, "Set-Cookie") {
			headers[strings.ToLower(key)] = strings.Join(values, ", ")
		}
	}
	return map[string]any{"status": response.StatusCode, "url": response.Request.URL.String(),
		"headers": headers, "body": decoded}, nil
}

func idjHeaders(values map[string]string) http.Header {
	result := http.Header{}
	for key, value := range values {
		if len(value) > 8192 || !httpguts.ValidHeaderFieldName(key) || !httpguts.ValidHeaderFieldValue(value) {
			continue
		}
		switch http.CanonicalHeaderKey(key) {
		case "Host", "Content-Length", "Transfer-Encoding", "Connection", "Proxy-Authorization", "Proxy-Connection", "Upgrade", "Accept-Encoding":
			continue
		}
		result.Set(key, value)
	}
	return result
}
