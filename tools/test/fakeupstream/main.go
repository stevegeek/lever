// Command fakeupstream is a deterministic stand-in for api.anthropic.com for
// the api-key live tests. Point broker.llm_upstream at it and it records the
// method, path and auth headers of every request, so a test can assert the
// real Console key arrived and the inbound capability token did not. It
// returns a minimal non-streaming Messages response so `claude` completes its
// turn.
//
// It records only the header values the broker forwarded; no key is embedded
// here.
//
// Usage: fakeupstream -addr 127.0.0.1:8098 -log /path/to/requests.log
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8098", "listen address")
	logPath := flag.String("log", "", "append a one-line record per request here (also stdout)")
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
		w.WriteHeader(http.StatusOK)
		w.Write(body)
	}

	log.Printf("fakeupstream listening on %s (log=%s)", *addr, *logPath)
	if err := http.ListenAndServe(*addr, http.HandlerFunc(h)); err != nil {
		log.Fatal(err)
	}
}
