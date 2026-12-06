package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

// lmtpConn is one LMTP client connection.
type lmtpConn struct {
	c net.Conn
	r *bufio.Reader
}

func (l *lmtpConn) reply(timeout time.Duration) (string, error) {
	_ = l.c.SetReadDeadline(time.Now().Add(timeout))
	var last string
	for {
		line, err := readBounded(l.r, maxLine)
		if err != nil {
			return last, err
		}
		last = strings.TrimRight(string(line), "\r\n")
		if len(last) < 4 || last[3] != '-' {
			return last, nil
		}
	}
}

func (l *lmtpConn) cmd(line string, want string, timeout time.Duration) error {
	_ = l.c.SetWriteDeadline(time.Now().Add(timeout))
	if _, err := fmt.Fprintf(l.c, "%s\r\n", line); err != nil {
		return err
	}
	got, err := l.reply(timeout)
	if err == nil && !strings.HasPrefix(got, want) {
		err = fmt.Errorf("%s: %s", strings.Fields(line)[0], got)
	}
	return err
}

// dialLMTP connects and reads the greeting within greetTimeout.
func dialLMTP(ctx context.Context, addr string, greetTimeout time.Duration) (*lmtpConn, string, error) {
	var nd net.Dialer
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := nd.DialContext(dctx, "tcp", addr)
	if err != nil {
		return nil, "", err
	}
	l := &lmtpConn{c: c, r: bufio.NewReader(c)}
	g, err := l.reply(greetTimeout)
	if err != nil {
		return l, g, err
	}
	if !strings.HasPrefix(g, "220 ") {
		_ = c.Close()
		return nil, g, fmt.Errorf("greeting %q", g)
	}
	return l, g, nil
}

// begin runs LHLO, MAIL FROM and one RCPT TO per recipient.
func (l *lmtpConn) begin(rcpts []string) error {
	if err := l.cmd("LHLO probe.example.net", "250", 30*time.Second); err != nil {
		return err
	}
	if err := l.cmd("MAIL FROM:<probe@example.net>", "250", 30*time.Second); err != nil {
		return err
	}
	for _, r := range rcpts {
		if err := l.cmd("RCPT TO:<"+r+">", "250", 60*time.Second); err != nil {
			return err
		}
	}
	return nil
}

// finish sends DATA and expects one 250 per recipient.
func (l *lmtpConn) finish(n int, size int) ([]string, error) {
	if err := l.cmd("DATA", "354", 30*time.Second); err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("From: probe@example.net\r\nSubject: reload probe\r\nMessage-ID: <")
	fmt.Fprintf(&b, "%d@probe.example.net>\r\n\r\n", time.Now().UnixNano())
	line := strings.Repeat("x", 76) + "\r\n"
	for b.Len() < size {
		b.WriteString(line)
	}
	b.WriteString("end\r\n.\r\n")
	_ = l.c.SetWriteDeadline(time.Now().Add(60 * time.Second))
	if _, err := l.c.Write([]byte(b.String())); err != nil {
		return nil, err
	}
	var codes []string
	for range n {
		got, err := l.reply(60 * time.Second)
		codes = append(codes, got)
		if err != nil {
			return codes, err
		}
		if !strings.HasPrefix(got, "250") {
			return codes, fmt.Errorf("DATA: %s", got)
		}
	}
	return codes, nil
}

func (l *lmtpConn) quit() {
	_ = l.c.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = fmt.Fprint(l.c, "QUIT\r\n")
	_ = l.c.Close()
}
