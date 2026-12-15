package main

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// saslProbe drives the real PLAIN auth socket, including bytes which cannot
// occur in subprocess argv. It never prints credentials or response fields.
func saslProbe(s settings) error {
	pw, err := saslFields(s)
	if err != nil {
		return err
	}
	if s.rip != "" && net.ParseIP(s.rip) == nil {
		return fmt.Errorf("invalid synthetic client address")
	}
	verdict, keys, err := saslLogin(s.protocol, s.user, pw, s.rip, strconv.Itoa(os.Getpid()))
	if err != nil {
		return err
	}
	if verdict != s.phase {
		return fmt.Errorf("SASL result=%s expected=%s fields=%v", verdict, s.phase, keys)
	}
	fmt.Printf("SASL %s %s (response fields suppressed)\n", s.protocol, verdict)
	return nil
}

// saslFlood runs -count logins at once in this one process (the login
// flood test: one process, not one per login, within edge Dovecot's pids
// limit). Login i is <local><i>@<domain> of -user from <-rip>.<i+1>. Each
// prints one line as it ends, "login <i> ok ..." when its result is -phase,
// otherwise "login <i> fail ..."; it exits 1 if any failed.
func saslFlood(s settings) error {
	pw, err := saslFields(s)
	if err != nil {
		return err
	}
	local, domain, ok := strings.Cut(s.user, "@")
	if !ok || s.count < 1 || s.count > 99 {
		return fmt.Errorf("invalid synthetic flood fields")
	}
	var mu sync.Mutex
	var failed atomic.Bool
	var wg sync.WaitGroup
	for i := range s.count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rip := fmt.Sprintf("%s.%d", s.rip, i+1)
			if net.ParseIP(rip) == nil {
				rip = ""
			}
			verdict, keys, err := saslLogin(s.protocol, fmt.Sprintf("%s%d@%s", local, i, domain), pw, rip, fmt.Sprintf("%d%02d", os.Getpid(), i))
			line := fmt.Sprintf("login %d ok SASL %s %s (response fields suppressed)", i, s.protocol, verdict)
			switch {
			case rip == "":
				line = fmt.Sprintf("login %d fail invalid synthetic client address", i)
			case err != nil:
				line = fmt.Sprintf("login %d fail %v", i, err)
			case verdict != s.phase:
				line = fmt.Sprintf("login %d fail SASL result=%s expected=%s fields=%v", i, verdict, s.phase, keys)
			}
			if !strings.HasPrefix(line, fmt.Sprintf("login %d ok", i)) {
				failed.Store(true)
			}
			mu.Lock()
			fmt.Println(line)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if failed.Load() {
		return errors.New("a flood login failed")
	}
	return nil
}

func saslFields(s settings) ([]byte, error) {
	pw, err := base64.StdEncoding.Strict().DecodeString(s.password64)
	if err != nil || len(pw) > 2048 {
		return nil, fmt.Errorf("invalid bounded synthetic password")
	}
	if len(s.user) > 254 || strings.ContainsAny(s.user, "\x00\r\n\t") || !strings.Contains(" imap pop3 smtp ", " "+s.protocol+" ") {
		return nil, fmt.Errorf("invalid synthetic SASL fields")
	}
	return pw, nil
}

// saslLogin runs one PLAIN login on Dovecot's auth-client socket and
// returns ok, failed, tempfail or unknown, with the failure's field names
// (never values).
func saslLogin(protocol, user string, pw []byte, rip, cpid string) (string, []string, error) {
	c, err := net.DialTimeout("unix", "/run/dovecot/auth-client", 2*time.Second)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = c.Close() }()
	if err = c.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return "", nil, err
	}
	if _, err = fmt.Fprintf(c, "VERSION\t1\t2\nCPID\t%s\n", cpid); err != nil {
		return "", nil, err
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
		return "", nil, fmt.Errorf("no bounded auth handshake")
	}
	plain := append([]byte("\x00"+user+"\x00"), pw...)
	if rip != "" {
		rip = "\trip=" + rip
	}
	if _, err = fmt.Fprintf(c, "AUTH\t1\tPLAIN\tservice=%s%s\tresp=%s\n", protocol, rip, base64.StdEncoding.EncodeToString(plain)); err != nil {
		return "", nil, err
	}
	if !scan.Scan() {
		return "", nil, fmt.Errorf("no SASL result")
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
	return verdict, keys, nil
}
