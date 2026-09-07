package runner

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// The bridge contains no business upload implementation. It grants one frozen
// execution access to in-memory credentials and bounded end-to-end TLS tunnels.
type uploadBridge struct {
	controller  *Controller
	key         string
	deadline    time.Time
	mu          sync.Mutex
	listener    net.Listener
	server      *http.Server
	connections map[net.Conn]bool
	active      int
	closed      bool
}

func (b *uploadBridge) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	if b.listener != nil {
		_ = b.listener.Close()
	}
	for conn := range b.connections {
		_ = conn.Close()
	}
	// Server.Close is safe here: request handlers never acquire b.mu while holding
	// the controller lock. Hijacked connections are tracked separately above.
	if b.server != nil {
		_ = b.server.Close()
	}
}
func (c *Controller) openUploadRoot() error {
	if c.cfg.UploadBridgeRoot == "" {
		return nil
	}
	root := filepath.Clean(c.cfg.UploadBridgeRoot)
	if e := os.MkdirAll(root, 0711); e != nil {
		return e
	}
	real, e := filepath.EvalSymlinks(root)
	if e != nil || real != root {
		return fail(400, "UNSAFE_UPLOAD_BRIDGE_ROOT")
	}
	lockPath := filepath.Join(root, "controller.lock")
	if info, e := os.Lstat(lockPath); e == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return fail(400, "UNSAFE_UPLOAD_BRIDGE_ROOT")
	}
	lock, e := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		lock.Close()
		return fail(409, "UPLOAD_BRIDGE_ALREADY_OWNED")
	}
	c.uploadLock = lock
	return nil
}
func (c *Controller) prepareUploadBridge(ctx context.Context, r Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := c.bridges[r.Key]; b != nil {
		return nil
	}
	if r.UploadPolicy == nil || r.UploadBridgeHostPath != filepath.Join(c.cfg.UploadBridgeHostRoot, r.Key) {
		return fail(409, "UPLOAD_BRIDGE_CONFIG_CHANGED")
	}
	root := filepath.Clean(c.cfg.UploadBridgeRoot)
	if e := os.MkdirAll(root, 0711); e != nil {
		return e
	}
	real, e := filepath.EvalSymlinks(root)
	if e != nil || real != root {
		return fail(500, "UNSAFE_UPLOAD_BRIDGE_ROOT")
	}
	dir := filepath.Join(root, r.Key)
	if e = os.MkdirAll(dir, 0755); e != nil {
		return e
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fail(500, "UNSAFE_UPLOAD_BRIDGE_DIRECTORY")
	}
	socket := filepath.Join(dir, "bridge.sock")
	if info, e = os.Lstat(socket); e == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fail(500, "UNSAFE_UPLOAD_BRIDGE_SOCKET")
		}
		if e = os.Remove(socket); e != nil {
			return e
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	listener, e := net.Listen("unix", socket)
	if e != nil {
		return e
	}
	if e = os.Chmod(socket, 0600); e == nil {
		e = os.Chown(socket, 1000, 1000)
	}
	if e != nil {
		listener.Close()
		return e
	}
	base := time.Now()
	if r.StartedAt != nil {
		base = *r.StartedAt
	}
	duration := time.Duration(r.UploadPolicy.MaxDuration)
	if time.Duration(r.Limits.Timeout) < duration {
		duration = time.Duration(r.Limits.Timeout)
	}
	b := &uploadBridge{controller: c, key: r.Key, deadline: base.Add(duration), listener: listener, connections: map[net.Conn]bool{}}
	b.server = &http.Server{Handler: b, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 4096}
	c.bridges[r.Key] = b
	go func() { _ = b.server.Serve(listener) }()
	return nil
}
func (b *uploadBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if time.Now().After(b.deadline) {
		http.Error(w, "UPLOAD_DEADLINE", http.StatusGone)
		return
	}
	if r.Method == http.MethodConnect {
		b.connect(w, r)
		return
	}
	if r.URL.RawQuery != "" {
		http.Error(w, "INVALID_BRIDGE_REQUEST", 400)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/credentials":
		c := b.controller
		c.mu.Lock()
		if !c.secretReadyLocked(b.key) {
			c.mu.Unlock()
			http.Error(w, "CREDENTIALS_UNAVAILABLE", 503)
			return
		}
		data := append([]byte{}, c.secrets[b.key].data...)
		c.mu.Unlock()
		defer clear(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	case r.Method == http.MethodGet && r.URL.Path == "/checkpoint":
		c := b.controller
		c.mu.Lock()
		v := c.records[b.key].UploadCheckpoint
		c.mu.Unlock()
		if v == nil {
			w.WriteHeader(204)
			return
		}
		respond(w, 200, v)
	case r.Method == http.MethodPut && r.URL.Path == "/checkpoint":
		var v UploadCheckpoint
		if e := decodeLimit(w, r, &v, 65536); e != nil {
			writeError(w, e)
			return
		}
		if e := b.controller.saveCheckpoint(b.key, v); e != nil {
			writeError(w, e)
			return
		}
		w.WriteHeader(204)
	default:
		http.Error(w, "BRIDGE_ROUTE_NOT_FOUND", 404)
	}
}
func (b *uploadBridge) connect(w http.ResponseWriter, r *http.Request) {
	authority := r.Host
	if r.URL.Host != authority || r.URL.Path != "" || r.URL.RawQuery != "" || !uploadAuthority(authority) {
		http.Error(w, "DESTINATION_FORBIDDEN", 403)
		return
	}
	c := b.controller
	c.mu.Lock()
	record, ok := c.records[b.key]
	if !ok || record.State.terminal() || record.CancelRequested || record.UploadPolicy == nil {
		c.mu.Unlock()
		http.Error(w, "UPLOAD_NOT_ACTIVE", 409)
		return
	}
	ips := append([]string{}, record.UploadPolicy.Addresses[authority]...)
	max := record.UploadPolicy.MaxConnections
	c.mu.Unlock()
	if len(ips) == 0 {
		http.Error(w, "DESTINATION_FORBIDDEN", 403)
		return
	}
	b.mu.Lock()
	if b.closed || b.active >= max {
		b.mu.Unlock()
		http.Error(w, "CONNECTION_LIMIT", 429)
		return
	}
	b.active++
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.active--; b.mu.Unlock() }()
	dialctx, cancel := context.WithDeadline(r.Context(), b.deadline)
	defer cancel()
	_, port, _ := net.SplitHostPort(authority)
	var upstream net.Conn
	var err error
	for _, ip := range ips {
		upstream, err = (&net.Dialer{Timeout: 5 * time.Second}).DialContext(dialctx, "tcp", net.JoinHostPort(ip, port))
		if err == nil {
			break
		}
	}
	if err != nil || upstream == nil {
		http.Error(w, "DESTINATION_UNAVAILABLE", 502)
		return
	}
	defer upstream.Close()
	hijack, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "BRIDGE_UNAVAILABLE", 500)
		return
	}
	client, buf, err := hijack.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.connections[client] = true
	b.connections[upstream] = true
	b.mu.Unlock()
	defer func() { b.mu.Lock(); delete(b.connections, client); delete(b.connections, upstream); b.mu.Unlock() }()
	_ = client.SetDeadline(b.deadline)
	_ = upstream.SetDeadline(b.deadline)
	if _, err = buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if buf.Flush() != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { b.copy(upstream, buf); done <- struct{}{} }()
	go func() { b.copy(client, upstream); done <- struct{}{} }()
	<-done
	_ = client.Close()
	_ = upstream.Close()
	<-done
}
func (b *uploadBridge) reserveBytes() int64 {
	c := b.controller
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.records[b.key]
	if r.State.terminal() || r.CancelRequested || r.UploadPolicy == nil || time.Now().After(b.deadline) {
		return 0
	}
	available := r.UploadPolicy.MaxBytes - r.UploadBytesUsed
	if available > 1<<20 {
		available = 1 << 20
	}
	if available <= 0 {
		return 0
	}
	// Reserve before transfer, so restart cannot reset a quota. Unused reservation
	// is intentionally not refunded after a connection failure or controller crash.
	r.UploadBytesUsed += available
	if c.saveLocked(r) != nil {
		return 0
	}
	return available
}
func (b *uploadBridge) copy(dst io.Writer, src io.Reader) {
	buffer := make([]byte, 32<<10)
	var allowance int64
	for {
		if allowance == 0 {
			allowance = b.reserveBytes()
			if allowance == 0 {
				return
			}
		}
		size := int64(len(buffer))
		if allowance < size {
			size = allowance
		}
		n, e := src.Read(buffer[:size])
		if n > 0 {
			written, err := dst.Write(buffer[:n])
			allowance -= int64(written)
			if err != nil || written != n {
				return
			}
		}
		if e != nil {
			return
		}
	}
}
