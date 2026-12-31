// Command fakeupstream is a deterministic stand-in for api.anthropic.com for
// the api-key live tests. Point broker.llm_upstream at it and it records the
// method, path and auth headers of every request, so a test can assert the
// real Console key arrived and the inbound capability token did not. It
// returns a minimal non-streaming Messages response so `claude` completes its
// turn.
//
// It records only the header values the broker forwarded; no key is embedded
// here. With -ratelimits it also answers with the four unified rate-limit
// headers a subscription's responses carry (5h at 0.18, 7d at 0.63, each
// resetting ahead of now), for the status line's gateway file.
//
// With -revoked FILE it refuses a bearer token that FILE holds, as the real
// API refuses a revoked one; while there is no such file it refuses none.
//
// Usage: fakeupstream -addr 127.0.0.1:8098 -log /path/to/requests.log [-ratelimits] [-revoked FILE]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8098", "listen address")
	logPath := flag.String("log", "", "append a one-line record per request here (also stdout)")
	rateLimits := flag.Bool("ratelimits", false, "answer with the unified rate-limit headers")
	revoked := flag.String("revoked", "", "refuse the bearer token this file holds")
	flag.Parse()

	var mu sync.Mutex
	record := func(line string) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Println(line)
		if *logPath != "" {
			f, err := os.OpenFile(*logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err == nil {
				fmt.Fprintln(f, line)
				f.Close()
			}
		}
	}

	h := func(w http.ResponseWriter, r *http.Request) {
		reqBody, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		r.Body.Close()
		record(fmt.Sprintf("HIT %s %s | authorization=%q | x-api-key=%q | anthropic-version=%q | anthropic-beta=%q",
			r.Method, r.URL.RequestURI(),
			r.Header.Get("Authorization"), r.Header.Get("x-api-key"), r.Header.Get("anthropic-version"), r.Header.Get("anthropic-beta")))
		if tok, err := os.ReadFile(*revoked); err == nil && r.Header.Get("Authorization") == "Bearer "+strings.TrimSpace(string(tok)) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"type":"error","error":{"type":"permission_error","message":"OAuth token has been revoked."}}`)
			return
		}
		// A request whose max_tokens is 100 or more is answered with that many
		// input tokens, so a test can spend a budget in a few calls.
		input := 1
		var rq struct {
			MaxTokens int `json:"max_tokens"`
		}
		if json.Unmarshal(reqBody, &rq) == nil && rq.MaxTokens >= 100 && rq.MaxTokens <= 1_000_000 {
			input = rq.MaxTokens
		}
		body, _ := json.Marshal(map[string]any{
			"id": "msg_fake", "type": "message", "role": "assistant", "model": "fake",
			"content":     []map[string]any{{"type": "text", "text": "ok"}},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": input, "output_tokens": 1},
		})
		w.Header().Set("Content-Type", "application/json")
		if *rateLimits {
			now := time.Now().Unix()
			w.Header().Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.18")
			w.Header().Set("Anthropic-Ratelimit-Unified-5h-Reset", strconv.FormatInt(now+3600, 10))
			w.Header().Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.63")
			w.Header().Set("Anthropic-Ratelimit-Unified-7d-Reset", strconv.FormatInt(now+5*86400, 10))
		}
		w.WriteHeader(http.StatusOK)
		w.Write(body)
	}

	log.Printf("fakeupstream listening on %s (log=%s)", *addr, *logPath)
	if err := http.ListenAndServe(*addr, http.HandlerFunc(h)); err != nil {
		log.Fatal(err)
	}
}
