package notifications

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
)

type Options struct {
	Host                             string
	Port                             int
	Secure                           bool
	Username, Password, From         string
	TLSConfig                        *tls.Config
	ConnectTimeout, OperationTimeout time.Duration
}
type Message struct{ From, To, Subject, Text, MessageID string }
type MailSendError struct{ Uncertain bool }

func (e *MailSendError) Error() string {
	if e.Uncertain {
		return "邮件发送结果未知，请核对收件端"
	}
	return "邮件未发送，请检查 SMTP 配置"
}

// SendSMTP always negotiates authenticated TLS before sending credentials or
// message data. A lost final DATA receipt remains uncertain and is not retried.
func SendSMTP(ctx context.Context, o Options, m Message) error {
	fail := func(uncertain bool) error { return &MailSendError{uncertain} }
	if o.Host == "" || o.Port < 1 || o.Port > 65535 {
		return fail(false)
	}
	if m.From == "" {
		m.From = o.From
	}
	for _, v := range []string{m.From, m.To, m.Subject, m.MessageID} {
		if strings.ContainsAny(v, "\r\n") {
			return fail(false)
		}
	}
	from, e := mail.ParseAddress(m.From)
	if e != nil {
		return fail(false)
	}
	to, e := mail.ParseAddress(m.To)
	if e != nil {
		return fail(false)
	}
	timeout := o.ConnectTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	operation := o.OperationTimeout
	if operation <= 0 {
		operation = 20 * time.Second
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: o.Host}
	if o.TLSConfig != nil {
		tc = o.TLSConfig.Clone()
		if tc.ServerName == "" {
			tc.ServerName = o.Host
		}
		if tc.MinVersion < tls.VersionTLS12 {
			tc.MinVersion = tls.VersionTLS12
		}
	}
	if tc.InsecureSkipVerify {
		return fail(false)
	}
	conn, e := (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", net.JoinHostPort(o.Host, fmt.Sprint(o.Port)))
	if e != nil {
		return fail(false)
	}
	defer conn.Close()
	rawConn := conn
	stop := context.AfterFunc(ctx, func() { rawConn.Close() })
	defer stop()
	deadline := time.Now().Add(operation)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn.SetDeadline(deadline)
	if o.Secure {
		t := tls.Client(conn, tc)
		if e = t.HandshakeContext(ctx); e != nil {
			return fail(false)
		}
		conn = t
	}
	client, e := smtp.NewClient(conn, o.Host)
	if e != nil {
		return fail(false)
	}
	defer client.Close()
	if !o.Secure {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return fail(false)
		}
		if e = client.StartTLS(tc); e != nil {
			return fail(false)
		}
	}
	if o.Username != "" {
		if e = client.Auth(smtp.PlainAuth("", o.Username, o.Password, o.Host)); e != nil {
			return fail(false)
		}
	}
	if e = client.Mail(from.Address); e != nil {
		return fail(false)
	}
	if e = client.Rcpt(to.Address); e != nil {
		return fail(false)
	}
	w, e := client.Data()
	if e != nil {
		return fail(false)
	}
	body := strings.ReplaceAll(strings.ReplaceAll(m.Text, "\r\n", "\n"), "\n", "\r\n")
	_, e = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n%s\r\n", from.String(), to.String(), mime.QEncoding.Encode("UTF-8", m.Subject), time.Now().Format(time.RFC1123Z), m.MessageID, body)
	if e == nil {
		e = w.Close()
	}
	if e != nil {
		var response *textproto.Error
		return fail(!(errors.As(e, &response) && response.Code >= 400))
	}
	// Receipt of 250 after DATA is definitive even if QUIT loses its response.
	_ = client.Quit()
	return nil
}
