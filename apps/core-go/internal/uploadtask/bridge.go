package uploadtask

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Bridge struct {
	Socket    string
	TLSConfig *tls.Config
}

func (b Bridge) localClient() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", b.Socket)
	}}, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func (b Bridge) Credentials(ctx context.Context) (Secrets, error) {
	var out Secrets
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://task/credentials", nil)
	response, e := b.localClient().Do(req)
	if e != nil {
		return out, errors.New("upload credentials unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return out, errors.New("upload credentials unavailable")
	}
	raw, e := io.ReadAll(io.LimitReader(response.Body, 65537))
	if e != nil || len(raw) > 65536 {
		return out, errors.New("upload credentials invalid")
	}
	defer clear(raw)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if e = decoder.Decode(&out); e != nil || decoder.Decode(new(any)) != io.EOF {
		return out, errors.New("upload credentials invalid")
	}
	return out, nil
}
func (b Bridge) Checkpoint(ctx context.Context, cp BridgeCheckpoint) error {
	raw, e := json.Marshal(cp)
	if e != nil || len(raw) > 65536 {
		return errors.New("upload checkpoint invalid")
	}
	req, _ := http.NewRequestWithContext(ctx, "PUT", "http://task/checkpoint", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	response, e := b.localClient().Do(req)
	if e != nil {
		return errors.New("upload checkpoint unavailable")
	}
	defer response.Body.Close()
	io.Copy(io.Discard, io.LimitReader(response.Body, 65537))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return errors.New("upload checkpoint not accepted")
	}
	return nil
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// The container has no IP network. All SDK TLS sockets traverse this bridge;
// controller policy pins the hostname to checked IPs before any bytes leave.
func (b Bridge) HTTPClient() *http.Client {
	return &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{Proxy: nil, TLSClientConfig: b.TLSConfig, MaxConnsPerHost: 2, MaxIdleConns: 4, ResponseHeaderTimeout: 30 * time.Second, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(address)
		portNumber, portErr := strconv.Atoi(port)
		if e != nil || portErr != nil || portNumber < 1 || portNumber > 65535 || host == "" || strings.ContainsAny(host, "\r\n /\\") {
			return nil, errors.New("upload destination rejected")
		}
		conn, e := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", b.Socket)
		if e != nil {
			return nil, errors.New("upload network unavailable")
		}
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		if _, e = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", address, address); e != nil {
			conn.Close()
			return nil, e
		}
		reader := bufio.NewReader(conn)
		response, e := http.ReadResponse(reader, &http.Request{Method: "CONNECT"})
		if e != nil || response.StatusCode != 200 {
			conn.Close()
			return nil, errors.New("upload destination rejected")
		}
		conn.SetDeadline(time.Time{})
		return bufferedConn{conn, reader}, nil
	}}}
}
