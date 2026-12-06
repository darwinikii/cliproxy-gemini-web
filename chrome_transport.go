package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
	"golang.org/x/net/proxy"
)

var errNotHTTP2 = errors.New("server did not negotiate HTTP/2")

type chromeRoundTripper struct {
	h1    *http.Transport
	h2    *http2.Transport
	local *http.Transport
}

func newChromeRoundTripper(proxyURL *url.URL) http.RoundTripper {
	proxyFunc := http.ProxyFromEnvironment
	if proxyURL != nil {
		proxyFunc = http.ProxyURL(proxyURL)
	}

	h1 := &http.Transport{
		Proxy:             proxyFunc,
		ForceAttemptHTTP2: false,
		MaxIdleConns:      100,
		IdleConnTimeout:   5 * time.Minute,
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialChromeTLS(ctx, network, addr, proxyURL, false)
		},
	}

	h2 := &http2.Transport{
		AllowHTTP:       false,
		ReadIdleTimeout: 30 * time.Second,
		PingTimeout:     15 * time.Second,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return dialChromeTLS(ctx, network, addr, proxyURL, true)
		},
	}

	local := &http.Transport{
		Proxy:           proxyFunc,
		MaxIdleConns:    32,
		IdleConnTimeout: 90 * time.Second,
	}

	return &chromeRoundTripper{
		h1:    h1,
		h2:    h2,
		local: local,
	}
}

func (rt *chromeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("invalid nil HTTP request")
	}
	if !strings.EqualFold(req.URL.Scheme, "https") || isLoopbackHost(req.URL.Host) {
		return rt.local.RoundTrip(req)
	}

	resp, err := rt.h2.RoundTrip(req)
	if err != nil && errors.Is(err, errNotHTTP2) {
		return rt.h1.RoundTrip(req)
	}
	return resp, err
}

func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func dialTCPWithProxy(ctx context.Context, network, addr string, proxyURL *url.URL) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	effectiveProxy := proxyURL
	if effectiveProxy == nil {
		if envProxy, err := http.ProxyFromEnvironment(&http.Request{
			URL: &url.URL{Scheme: "https", Host: addr},
		}); err == nil && envProxy != nil {
			effectiveProxy = envProxy
		}
	}

	if effectiveProxy == nil {
		return dialer.DialContext(ctx, network, addr)
	}

	switch strings.ToLower(effectiveProxy.Scheme) {
	case "socks5", "socks5h":
		pd, err := proxy.FromURL(effectiveProxy, dialer)
		if err != nil {
			return nil, fmt.Errorf("create SOCKS5 proxy dialer: %w", err)
		}
		if ctxDialer, ok := pd.(proxy.ContextDialer); ok {
			return ctxDialer.DialContext(ctx, network, addr)
		}
		return pd.Dial(network, addr)

	case "http", "https":
		proxyAddr := effectiveProxy.Host
		if _, _, err := net.SplitHostPort(proxyAddr); err != nil {
			if strings.EqualFold(effectiveProxy.Scheme, "https") {
				proxyAddr = net.JoinHostPort(proxyAddr, "443")
			} else {
				proxyAddr = net.JoinHostPort(proxyAddr, "80")
			}
		}
		rawConn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, fmt.Errorf("dial HTTP proxy %s: %w", proxyAddr, err)
		}
		var proxyConn net.Conn = rawConn
		if strings.EqualFold(effectiveProxy.Scheme, "https") {
			proxyHost, _, _ := net.SplitHostPort(proxyAddr)
			tlsConn := tls.Client(rawConn, &tls.Config{ServerName: proxyHost})
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				rawConn.Close()
				return nil, fmt.Errorf("TLS handshake with proxy %s: %w", proxyAddr, err)
			}
			proxyConn = tlsConn
		}

		var connectReq strings.Builder
		connectReq.WriteString("CONNECT ")
		connectReq.WriteString(addr)
		connectReq.WriteString(" HTTP/1.1\r\nHost: ")
		connectReq.WriteString(addr)
		connectReq.WriteString("\r\n")
		if effectiveProxy.User != nil {
			creds := effectiveProxy.User.String()
			connectReq.WriteString("Proxy-Authorization: Basic ")
			connectReq.WriteString(base64.StdEncoding.EncodeToString([]byte(creds)))
			connectReq.WriteString("\r\n")
		}
		connectReq.WriteString("\r\n")

		if deadline, ok := ctx.Deadline(); ok {
			_ = proxyConn.SetDeadline(deadline)
		}
		if _, err := proxyConn.Write([]byte(connectReq.String())); err != nil {
			proxyConn.Close()
			return nil, fmt.Errorf("write proxy CONNECT: %w", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(proxyConn), &http.Request{Method: http.MethodConnect})
		if err != nil {
			proxyConn.Close()
			return nil, fmt.Errorf("read proxy CONNECT response: %w", err)
		}
		resp.Body.Close()
		_ = proxyConn.SetDeadline(time.Time{})
		if resp.StatusCode != http.StatusOK {
			proxyConn.Close()
			return nil, fmt.Errorf("proxy CONNECT rejected with status %d", resp.StatusCode)
		}
		return proxyConn, nil

	default:
		return dialer.DialContext(ctx, network, addr)
	}
}

func dialChromeTLS(ctx context.Context, network, addr string, proxyURL *url.URL, allowH2 bool) (net.Conn, error) {
	rawConn, err := dialTCPWithProxy(ctx, network, addr, proxyURL)
	if err != nil {
		return nil, err
	}

	serverName := addr
	if host, _, err := net.SplitHostPort(addr); err == nil {
		serverName = host
	}

	tlsCfg := &utls.Config{ServerName: serverName}
	var uconn *utls.UConn

	if !allowH2 {
		if spec, err := utls.UTLSIdToSpec(utls.HelloChrome_Auto); err == nil {
			for _, ext := range spec.Extensions {
				if alpn, ok := ext.(*utls.ALPNExtension); ok {
					alpn.AlpnProtocols = []string{"http/1.1"}
				}
			}
			uconn = utls.UClient(rawConn, tlsCfg, utls.HelloCustom)
			if err := uconn.ApplyPreset(&spec); err != nil {
				rawConn.Close()
				return nil, fmt.Errorf("apply Chrome HTTP/1.1 uTLS preset: %w", err)
			}
		}
	}
	if uconn == nil {
		uconn = utls.UClient(rawConn, tlsCfg, utls.HelloChrome_Auto)
	}

	if err := uconn.HandshakeContext(ctx); err != nil {
		rawConn.Close()
		return nil, err
	}

	if allowH2 && uconn.ConnectionState().NegotiatedProtocol != http2.NextProtoTLS {
		uconn.Close()
		return nil, errNotHTTP2
	}

	return uconn, nil
}
