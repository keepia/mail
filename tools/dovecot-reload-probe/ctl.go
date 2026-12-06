package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
)

// request is one control command. Fields that a command does not use stay
// zero.
type request struct {
	Cmd      string   `json:"cmd"`
	Target   string   `json:"target"`
	Proto    string   `json:"proto"`
	Group    string   `json:"group"`
	Gen      int      `json:"gen"`
	Users    []string `json:"users"`
	Marker   string   `json:"marker"`
	Timeout  float64  `json:"timeout"`
	Hold     float64  `json:"hold"`
	Count    int      `json:"count"`
	Max      int      `json:"max"`
	Name     string   `json:"name"`
	Key      string   `json:"key"`
	Leaf     string   `json:"leaf"`
	Password string   `json:"password"`
	Expect   string   `json:"expect"`
	Body     string   `json:"body"`
	Size     int      `json:"size"`
	Flip     bool     `json:"flip"`
	// KeepAlive sends the doveadm API request without "Connection:
	// close" (api command).
	KeepAlive bool `json:"keepalive"`
}

type reply map[string]any

type handler func(context.Context, request) (reply, error)

// maxRequest bounds one control line.
const maxRequest = 1 << 20

// serve answers one command per connection, one at a time, until ctx ends.
func serve(ctx context.Context, path string, h handler) error {
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	fmt.Println("READY control socket", path)
	var mu sync.Mutex
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func() {
			defer c.Close()
			r := bufio.NewReaderSize(c, 4096)
			line, err := readBounded(r, maxRequest)
			var q request
			out := reply{"ok": false}
			if err == nil {
				err = json.Unmarshal(line, &q)
			}
			if err == nil {
				mu.Lock()
				var res reply
				res, err = h(ctx, q)
				mu.Unlock()
				if res != nil {
					out = res
				}
				if _, set := out["ok"]; !set {
					out["ok"] = err == nil
				}
			}
			if err != nil {
				out["ok"] = false
				out["error"] = err.Error()
			}
			b, _ := json.Marshal(out)
			_, _ = c.Write(append(b, '\n'))
		}()
	}
}

func readBounded(r *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	for {
		chunk, err := r.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > max {
			return nil, errors.New("line too long")
		}
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

// ctl sends cmd and prints the reply. The exit status is 0 only for
// "ok": true.
func ctl(path, cmd string) int {
	if !json.Valid([]byte(cmd)) {
		fmt.Fprintln(os.Stderr, "ctl: command is not JSON")
		return 2
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ctl:", err)
		return 2
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Minute))
	if _, err = c.Write(append([]byte(cmd), '\n')); err != nil {
		fmt.Fprintln(os.Stderr, "ctl:", err)
		return 2
	}
	line, err := readBounded(bufio.NewReader(c), 64<<20)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ctl:", err)
		return 2
	}
	_, _ = os.Stdout.Write(line)
	var out struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal(line, &out) != nil || !out.OK {
		return 1
	}
	return 0
}
