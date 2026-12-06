package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// maxAPIBody bounds a doveadm HTTP response (the plan's who limit).
const maxAPIBody = 512 << 10

// apiResult is one doveadm HTTP API call: the HTTP status, and for a 200
// the single response tuple.
type apiResult struct {
	Status int             `json:"status"`
	Kind   string          `json:"kind"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// doveadmCall posts one command with "Connection: close". key "" sends no
// Authorization header. Redirects are refused and no proxy or compression
// is used.
func doveadmCall(ctx context.Context, addr, key, command string, params map[string]any) (apiResult, error) {
	return doveadmCallConn(ctx, addr, key, command, params, false)
}

// doveadmCallConn is doveadmCall; keepAlive leaves out "Connection: close".
// Dovecot 2.4.5 never answers a refused (401) request that asks to close
// the connection, and the doveadm process stays busy with it
// (dovecot-reload.md, M4).
func doveadmCallConn(ctx context.Context, addr, key, command string, params map[string]any, keepAlive bool) (apiResult, error) {
	if params == nil {
		params = map[string]any{}
	}
	tag := fmt.Sprintf("t%d", time.Now().UnixNano())
	body, err := json.Marshal([]any{[]any{command, params, tag}})
	if err != nil {
		return apiResult{}, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/doveadm/v1", bytes.NewReader(body))
	if err != nil {
		return apiResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "X-Dovecot-API "+base64.StdEncoding.EncodeToString([]byte(key)))
	}
	tr := &http.Transport{Proxy: nil, DisableCompression: true, DisableKeepAlives: !keepAlive,
		DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("redirect refused")
	}}
	resp, err := client.Do(req)
	if err != nil {
		return apiResult{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIBody+1))
	if err != nil {
		return apiResult{Status: resp.StatusCode}, err
	}
	if len(raw) > maxAPIBody {
		return apiResult{Status: resp.StatusCode}, errors.New("response above the size limit")
	}
	out := apiResult{Status: resp.StatusCode}
	if resp.StatusCode != http.StatusOK {
		return out, nil
	}
	kind, data, err := parseAPIResponse(raw, tag)
	out.Kind, out.Data = kind, data
	return out, err
}

// parseAPIResponse accepts exactly one ["doveadmResponse"|"error", data,
// tag] tuple with the request's tag.
func parseAPIResponse(raw []byte, tag string) (string, json.RawMessage, error) {
	var tuples [][]json.RawMessage
	if err := json.Unmarshal(raw, &tuples); err != nil {
		return "", nil, fmt.Errorf("response is not a tuple list: %w", err)
	}
	if len(tuples) != 1 || len(tuples[0]) != 3 {
		return "", nil, errors.New("response is not exactly one tuple of three")
	}
	var kind, gotTag string
	if json.Unmarshal(tuples[0][0], &kind) != nil || json.Unmarshal(tuples[0][2], &gotTag) != nil {
		return "", nil, errors.New("response tuple has no kind or tag")
	}
	if gotTag != tag {
		return "", nil, errors.New("response tag differs")
	}
	if kind != "doveadmResponse" && kind != "error" {
		return "", nil, fmt.Errorf("unknown response kind %q", kind)
	}
	return kind, tuples[0][1], nil
}

// whoRow is one row of who with separate connections. The stock columns
// are recorded as they come.
type whoRow map[string]string

func parseWho(data json.RawMessage) ([]whoRow, error) {
	var rows []map[string]any
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	out := make([]whoRow, 0, len(rows))
	for _, r := range rows {
		w := whoRow{}
		for k, v := range r {
			switch t := v.(type) {
			case string:
				w[k] = t
			default:
				b, _ := json.Marshal(t)
				w[k] = string(b)
			}
		}
		out = append(out, w)
	}
	return out, nil
}
