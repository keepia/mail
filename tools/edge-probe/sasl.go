package main

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

// saslProbe drives the real PLAIN auth socket, including bytes which cannot
// occur in subprocess argv. It never prints credentials or response fields.
func saslProbe(s settings) error {
	pw, err := base64.StdEncoding.Strict().DecodeString(s.password64)
	if err != nil || len(pw) > 2048 {
		return fmt.Errorf("invalid bounded synthetic password")
	}
	if len(s.user) > 254 || strings.ContainsAny(s.user, "\x00\r\n\t") || !strings.Contains(" imap pop3 smtp ", " "+s.protocol+" ") {
		return fmt.Errorf("invalid synthetic SASL fields")
	}
	c, err := net.DialTimeout("unix", "/run/dovecot/auth-client", 2*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err = c.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return err
	}
	if _, err = fmt.Fprintf(c, "VERSION\t1\t2\nCPID\t%d\n", os.Getpid()); err != nil {
		return err
	}
	scan := bufio.NewScanner(c)
	scan.Buffer(make([]byte, 1024), 8192)
	ready := false
	for i := 0; i < 20 && scan.Scan(); i++ {
		if scan.Text() == "DONE" {
			ready = true
			break
		}
	}
	if !ready {
		return fmt.Errorf("no bounded auth handshake")
	}
	plain := append([]byte("\x00"+s.user+"\x00"), pw...)
	rip := ""
	if s.rip != "" {
		if net.ParseIP(s.rip) == nil {
			return fmt.Errorf("invalid synthetic client address")
		}
		rip = "\trip=" + s.rip
	}
	if _, err = fmt.Fprintf(c, "AUTH\t1\tPLAIN\tservice=%s%s\tresp=%s\n", s.protocol, rip, base64.StdEncoding.EncodeToString(plain)); err != nil {
		return err
	}
	if !scan.Scan() {
		return fmt.Errorf("no SASL result")
	}
	line := scan.Text()
	verdict := "unknown"
	if strings.HasPrefix(line, "OK\t1\t") {
		verdict = "ok"
	}
	var keys []string
	if strings.HasPrefix(line, "FAIL\t1") {
		verdict = "failed"
		// The field names only (never values), for the failure message.
		for _, field := range strings.Split(line, "\t")[2:] {
			key, value, _ := strings.Cut(field, "=")
			if key == "code" {
				key += "=" + value
			}
			keys = append(keys, key)
			// Dovecot 2.4 marks a temporary failure as code=temp_fail
			// (2.2 sent a bare temp).
			if field == "temp" || field == "code=temp_fail" {
				verdict = "tempfail"
			}
		}
	}
	if verdict != s.phase {
		return fmt.Errorf("SASL result=%s expected=%s fields=%v", verdict, s.phase, keys)
	}
	fmt.Printf("SASL %s %s (response fields suppressed)\n", s.protocol, verdict)
	return nil
}
