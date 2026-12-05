// Command edge-postfix-probe is a bounded, synthetic SMTP client run inside a
// real Postfix fixture container. It never sends DATA, so no mail is accepted
// or delivered. It is not copied into production images.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"os"
	"strings"
	"time"
)

const smtpAddress = "127.0.0.1:2526"

func main() {
	mode := flag.String("mode", "", "ready, recipients, partial or unavailable (synthetic only)")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := probe(ctx, *mode); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL edge-postfix-probe:", err)
		os.Exit(1)
	}
}

type smtpPeer struct {
	conn   net.Conn
	reader *textproto.Reader
}

func connect(ctx context.Context) (*smtpPeer, error) {
	c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", smtpAddress)
	if err != nil {
		return nil, errors.New("fixture SMTP unavailable")
	}
	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err = c.SetDeadline(deadline); err != nil {
		_ = c.Close()
		return nil, err
	}
	p := &smtpPeer{c, textproto.NewReader(bufio.NewReader(io.LimitReader(c, 64<<10)))}
	if _, err = p.reply("greeting", 220); err != nil {
		_ = c.Close()
		return nil, err
	}
	if _, err = p.command("EHLO", "EHLO fixture.invalid", 250); err != nil {
		_ = c.Close()
		return nil, err
	}
	return p, nil
}

func (p *smtpPeer) reply(label string, want int) (string, error) {
	code, msg, err := p.reader.ReadResponse(0)
	if err != nil && code == 0 {
		return "", fmt.Errorf("%s: bounded SMTP reply unavailable", label)
	}
	if code != want {
		return msg, fmt.Errorf("%s: status %d %q want %d", label, code, msg, want)
	}
	return msg, nil
}

func (p *smtpPeer) command(label, line string, want int) (string, error) {
	if _, err := io.WriteString(p.conn, line+"\r\n"); err != nil {
		return "", fmt.Errorf("%s: write unavailable", label)
	}
	return p.reply(label, want)
}

// rcpt runs MAIL FROM and one RCPT TO without DATA and returns the RCPT reply text.
func rcpt(ctx context.Context, sender, recipient string, want int) (string, error) {
	p, err := connect(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = p.conn.Close() }()
	if _, err = p.command("MAIL "+sender, "MAIL FROM:<"+sender+">", 250); err != nil {
		return "", err
	}
	msg, err := p.command("RCPT "+recipient, "RCPT TO:<"+recipient+">", want)
	if err != nil {
		return msg, err
	}
	_, err = p.command("QUIT", "QUIT", 221)
	return msg, err
}

type recipientCase struct {
	address string
	code    int
}

// unknownText is the 550 text without the address. Unknown, disabled and
// inactive-domain recipients must get the same one (R-DISABLED-AS-UNKNOWN).
func unknownText(address, msg string) string {
	return strings.Replace(msg, "<"+address+">", "<>", 1)
}

func recipients(ctx context.Context) error {
	var unknown string
	for _, tc := range []recipientCase{
		{"one@example.test", 250}, {"one@alias.test", 250}, {"list@example.test", 250},
		{"catchall@example.test", 250}, {"inactive@example.test", 250}, {"other@other.test", 250},
		{"disabled@example.test", 550}, {"empty@example.test", 550}, {"missing@other.test", 550}, {"one@inactive.test", 550},
		{"foreign@foreign.test", 554},
	} {
		msg, err := rcpt(ctx, "outside@sender.test", tc.address, tc.code)
		if err != nil {
			return err
		}
		if tc.code == 550 {
			if !strings.HasPrefix(msg, "5.1.1 ") {
				return fmt.Errorf("recipient %s: %q is not 5.1.1", tc.address, msg)
			}
			if unknown == "" {
				unknown = unknownText(tc.address, msg)
			} else if got := unknownText(tc.address, msg); got != unknown {
				return fmt.Errorf("recipient %s: %q differs from %q", tc.address, got, unknown)
			}
		}
		if tc.code == 554 && !strings.Contains(msg, "Relay access denied") {
			return fmt.Errorf("recipient %s: %q is not a relay refusal", tc.address, msg)
		}
		fmt.Printf("recipient %s: %d %s\n", tc.address, tc.code, msg)
	}
	// The null reverse path grants no relay either.
	for _, tc := range []recipientCase{{"one@example.test", 250}, {"foreign@foreign.test", 554}} {
		if _, err := rcpt(ctx, "", tc.address, tc.code); err != nil {
			return err
		}
	}
	fmt.Println("null sender: local 250, foreign 554; no DATA sent")
	return nil
}

func probe(ctx context.Context, mode string) error {
	switch mode {
	case "ready":
		for {
			p, err := connect(ctx)
			if err == nil {
				_ = p.conn.Close()
				fmt.Println("Postfix SMTP ready")
				return nil
			}
			if !pause(ctx) {
				return errors.New("fixture SMTP startup deadline")
			}
		}
	case "recipients":
		return recipients(ctx)
	case "partial":
		// A partial alias and an unroutable mailbox defer as a whole; a
		// healthy recipient is still accepted.
		for _, tc := range []recipientCase{{"partial@example.test", 451}, {"unavailable@example.test", 451}, {"one@example.test", 250}} {
			if _, err := rcpt(ctx, "outside@sender.test", tc.address, tc.code); err != nil {
				return err
			}
		}
		fmt.Println("partial alias and unroutable target defer; healthy recipient 250")
	case "unavailable":
		// No replica, past the store deadline or no service: every recipient
		// defers, including the foreign one (no relay decision without maps).
		for _, address := range []string{"one@example.test", "disabled@example.test", "missing@other.test", "foreign@foreign.test"} {
			if _, err := rcpt(ctx, "outside@sender.test", address, 451); err != nil {
				return err
			}
		}
		fmt.Println("unavailable maps: every recipient 451, never 550 or 250")
	default:
		return errors.New("unknown fixture mode")
	}
	return nil
}

// pause waits a short backoff between startup probes; false once ctx is done.
func pause(ctx context.Context) bool {
	t := time.NewTimer(50 * time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
