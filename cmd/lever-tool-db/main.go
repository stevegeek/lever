// Command lever-tool-db is the reference first-party capability-aware tool:
// a SQLite DB (seeded with tables A, B and C at start) whose read operation
// is exposed over MCP via captool, with a hard table
// allowlist backstop. It is the acceptance vehicle.
package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/stevegeek/lever/v2/internal/logging"
	"log"
	"log/slog"
	"net/http"
	"os"

	"github.com/stevegeek/lever/v2/captool"
	"github.com/stevegeek/lever/v2/internal/buildstamp"
)

// Version is the release the MCP serverInfo reports, with the build's commit
// (buildstamp). The Makefile stamps it with -ldflags "-X main.Version=..."
// (LEVER_TOOL_DB_LDFLAGS); a plain `go build` reports "dev".
var Version = "dev"

// readBackstop enforces the tool's hard invariants regardless of the token:
// read-only and table ∈ {A,B}.
func readBackstop(ctx captool.ValidatedContext, args map[string]string) error {
	if ctx.Operation != "read" {
		return fmt.Errorf("ref: backstop: only read is permitted")
	}
	if !allowedTables[args["table"]] {
		return fmt.Errorf("ref: backstop: table %q is forbidden", args["table"])
	}
	return nil
}

func buildServer(store *Store, name, backend, adminURL string) (*captool.Server, error) {
	return captool.New(captool.Config{
		Name: name, Version: buildstamp.Describe(Version), Backend: backend, AdminURL: adminURL,
		Log: slog.Default(), // lever's log shape: main installs it
		Operations: []captool.Operation{{
			Name: "read", Description: "read rows from an allowed table filtered by owner",
			Params: []captool.ParamSpec{
				{Name: "table", Type: "string", Description: "table name (A or B)"},
				{Name: "filter", Type: "string", Description: "owner to filter by"},
			},
			CaveatParam: map[string]string{"table": "table", "filter": "filter"},
			Backstop:    readBackstop,
			Handler: func(_ captool.ValidatedContext, a map[string]string) (any, error) {
				return store.Read(a["table"], a["filter"])
			},
		}},
	})
}

func main() {
	logging.Install(os.Stderr, "lever-tool-db")
	name := flag.String("name", "db", "tool/registry name")
	backend := flag.String("backend", "127.0.0.1:3201", "MCP listen address")
	admin := flag.String("admin", "http://127.0.0.1:3401", "broker admin base URL")
	dsn := flag.String("dsn", "file:ref.db", "sqlite DSN")
	flag.Parse()

	store, err := OpenStore(*dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer store.Close()
	srv, err := buildServer(store, *name, *backend, *admin)
	if err != nil {
		log.Fatal(err)
	}
	if err := srv.Register(context.Background()); err != nil {
		log.Fatalf("register with broker: %v", err)
	}
	log.Printf("lever-tool-db %q serving MCP on %s", *name, *backend)
	log.Fatal(http.ListenAndServe(*backend, srv.Handler()))
}
