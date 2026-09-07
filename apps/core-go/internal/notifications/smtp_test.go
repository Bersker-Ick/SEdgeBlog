package notifications

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSMTPRealTLSReceipts(t *testing.T) {
	certServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	cert := certServer.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(certServer.Certificate())
	certServer.Close()
	for _, mode := range []string{"accepted", "rejected", "lost-final-receipt", "plaintext"} {
		t.Run(mode, func(t *testing.T) {
			listener, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			defer listener.Close()
			received := make(chan string, 1)
			go func() {
				conn, e := listener.Accept()
				if e != nil {
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				if mode != "plaintext" {
					tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
					if tc.Handshake() != nil {
						return
					}
					conn = tc
				}
				reader := bufio.NewReader(conn)
				fmt.Fprint(conn, "220 localhost ESMTP\r\n")
				var data strings.Builder
				for {
					line, e := reader.ReadString('\n')
					if e != nil {
						return
					}
					switch {
					case strings.HasPrefix(line, "EHLO"):
						fmt.Fprint(conn, "250 localhost\r\n")
					case strings.HasPrefix(line, "MAIL"), strings.HasPrefix(line, "RCPT"):
						fmt.Fprint(conn, "250 OK\r\n")
					case strings.HasPrefix(line, "DATA"):
						fmt.Fprint(conn, "354 continue\r\n")
						for {
							line, e = reader.ReadString('\n')
							if e != nil {
								return
							}
							if line == ".\r\n" {
								break
							}
							data.WriteString(line)
						}
						received <- data.String()
						if mode == "lost-final-receipt" {
							return
						}
						if mode == "rejected" {
							fmt.Fprint(conn, "550 rejected\r\n")
						} else {
							fmt.Fprint(conn, "250 queued\r\n")
						}
					case strings.HasPrefix(line, "QUIT"):
						fmt.Fprint(conn, "221 bye\r\n")
						return
					default:
						fmt.Fprint(conn, "500 denied\r\n")
					}
				}
			}()
			host, port, _ := net.SplitHostPort(listener.Addr().String())
			n, _ := strconv.Atoi(port)
			e = SendSMTP(context.Background(), Options{Host: host, Port: n, Secure: mode != "plaintext", From: "sender@example.com", TLSConfig: &tls.Config{RootCAs: roots}, OperationTimeout: 2 * time.Second}, Message{To: "reader@example.com", Subject: "留言回复", Text: "正文\n.second", MessageID: "<test@sedgeblog.local>"})
			if mode == "accepted" {
				if e != nil {
					t.Fatal(e)
				}
			} else {
				mailErr, ok := e.(*MailSendError)
				if !ok || mailErr.Uncertain != (mode == "lost-final-receipt") {
					t.Fatalf("mode=%s err=%#v", mode, e)
				}
			}
			if mode != "plaintext" {
				select {
				case data := <-received:
					if !strings.Contains(data, "Message-ID: <test@sedgeblog.local>") || !strings.Contains(data, "正文") {
						t.Fatal("message content missing")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("missing SMTP data")
				}
			}
		})
	}
}
