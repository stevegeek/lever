package host

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/termsafe"
)

// newChatAdminCmd is `lever chat admin`: the operator's side of a central
// chat server that takes connection requests. It talks to the running
// server over its admin socket, in the state directory chat-server.yaml
// names, so it works only on the server's own host and as its user.
func newChatAdminCmd() *cobra.Command {
	var path string
	c := &cobra.Command{
		Use:   "admin",
		Short: "List and answer the connection requests of a central chat server",
		Long: "The operator's commands for a central chat server (`lever chat serve --config`) that sets\n" +
			"`requests: true`. They talk to the running server over its admin socket in the state directory,\n" +
			"so they run on the server's host as its user.\n\n" +
			"An instance that asks to connect appears as a request with its name, its description (text the\n" +
			"instance wrote, not verified) and its fingerprint. Compare the fingerprint with the one the\n" +
			"instance's operator sent you by another channel, and approve only if they match.",
	}
	c.PersistentFlags().StringVar(&path, "config", "", "the server's chat-server.yaml (required)")
	client := func() (*chatserver.AdminClient, error) {
		if path == "" {
			return nil, cli.WithExitCode(fmt.Errorf("chat admin: --config chat-server.yaml is required"), 2)
		}
		f, err := config.LoadChatServer(path)
		if err != nil {
			return nil, cli.WithExitCode(fmt.Errorf("chat admin: %w", err), 1)
		}
		return chatserver.NewAdminClient(chatserver.AdminSocket(f.State)), nil
	}
	list := &cobra.Command{
		Use:   "list",
		Args:  cobra.NoArgs,
		Short: "Show the requests waiting and the instances served",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ac, err := client()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			st, err := ac.State(ctx)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("chat admin: %w", err), 1)
			}
			printAdminState(cmd.OutOrStdout(), st)
			return nil
		},
	}
	approve := &cobra.Command{
		Use:   "approve ID FINGERPRINT",
		Args:  cobra.MinimumNArgs(2),
		Short: "Serve the instance of a request, once you typed the fingerprint you compared",
		RunE: func(cmd *cobra.Command, args []string) error {
			return adminAct(cmd, client, chatserver.AdminPathApprove, chatserver.AdminAction{ID: args[0], Fingerprint: strings.Join(args[1:], " ")}, "approved "+args[0])
		},
	}
	one := func(use, short, apath, done string) *cobra.Command {
		return &cobra.Command{Use: use + " ID", Args: cobra.ExactArgs(1), Short: short,
			RunE: func(cmd *cobra.Command, args []string) error {
				return adminAct(cmd, client, apath, chatserver.AdminAction{ID: args[0]}, done+" "+args[0])
			}}
	}
	roomCmd := &cobra.Command{
		Use:   "room",
		Short: "Make shared rooms, and say which instances and agents are in them",
		Long: "A shared room is a room on the server that more than one of its instances may read and post in.\n" +
			"Nothing is shared by default: an instance is in a room only once you add it here, with the agents\n" +
			"of it that may take part (people of an instance may always take part). An instance's own operator\n" +
			"must also opt in on its side before its agents see the room.",
	}
	roomDo := func(cmd *cobra.Command, apath string, a chatserver.AdminRoomAction) (chatserver.SharedRoom, error) {
		ac, err := client()
		if err != nil {
			return chatserver.SharedRoom{}, err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		r, err := ac.Room(ctx, apath, a)
		if err != nil {
			return r, cli.WithExitCode(fmt.Errorf("chat admin: %w", err), 1)
		}
		return r, nil
	}
	roomCmd.AddCommand(
		&cobra.Command{Use: "create NAME", Args: cobra.ExactArgs(1), Short: "Make a shared room with no members",
			RunE: func(cmd *cobra.Command, args []string) error {
				r, err := roomDo(cmd, chatserver.AdminPathRoomCreate, chatserver.AdminRoomAction{Name: args[0]})
				if err == nil {
					cmd.Println("created room", termsafe.Sanitize(r.ID))
				}
				return err
			}},
		&cobra.Command{Use: "delete ROOM", Args: cobra.ExactArgs(1), Short: "Delete a shared room and its messages",
			RunE: func(cmd *cobra.Command, args []string) error {
				_, err := roomDo(cmd, chatserver.AdminPathRoomDelete, chatserver.AdminRoomAction{Room: args[0]})
				if err == nil {
					cmd.Println("deleted room", termsafe.Sanitize(args[0]))
				}
				return err
			}},
		&cobra.Command{Use: "add ROOM INSTANCE [AGENT...]", Args: cobra.MinimumNArgs(2),
			Short: "Add a served instance to a room, or set which of its agents may take part",
			RunE: func(cmd *cobra.Command, args []string) error {
				_, err := roomDo(cmd, chatserver.AdminPathRoomMember, chatserver.AdminRoomAction{Room: args[0], Instance: args[1], Agents: args[2:]})
				if err == nil {
					cmd.Println("set", termsafe.Sanitize(args[1]), "in room", termsafe.Sanitize(args[0]))
				}
				return err
			}},
		&cobra.Command{Use: "remove ROOM INSTANCE", Args: cobra.ExactArgs(2), Short: "Take an instance out of a room at once",
			RunE: func(cmd *cobra.Command, args []string) error {
				_, err := roomDo(cmd, chatserver.AdminPathRoomLeave, chatserver.AdminRoomAction{Room: args[0], Instance: args[1]})
				if err == nil {
					cmd.Println("removed", termsafe.Sanitize(args[1]), "from room", termsafe.Sanitize(args[0]))
				}
				return err
			}},
	)
	web := &cobra.Command{
		Use:   "web",
		Args:  cobra.NoArgs,
		Short: "Print the address of the admin web page, with its sign-in token",
		Long: "The admin web page is on a loopback address (admin_listen in chat-server.yaml), plain HTTP: reach it from\n" +
			"another machine through an SSH tunnel (ssh -L 7444:127.0.0.1:7444 host). The link carries the token in its\n" +
			"fragment, which the browser does not send anywhere; the page keeps it for that tab only. The token is the\n" +
			"file admin-token in the server's state directory (0600): treat the link like a password.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if path == "" {
				return cli.WithExitCode(fmt.Errorf("chat admin: --config chat-server.yaml is required"), 2)
			}
			f, err := config.LoadChatServer(path)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("chat admin: %w", err), 1)
			}
			if f.AdminListen == "" {
				return cli.WithExitCode(fmt.Errorf("chat admin: set admin_listen in %s (a loopback address such as 127.0.0.1:7444) and restart the server", path), 1)
			}
			tok, err := chatserver.ReadAdminToken(f.State)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("chat admin: %w (the server makes it when it starts with admin_listen set)", err), 1)
			}
			// Print the link only if this server holds the address: when it is
			// down, another local user could have taken the port, and the link
			// would hand them the token. The admin socket (0700 directory, peer
			// user checked) is the server's own; it names the address its page
			// is bound to, which no one else can hold while it runs.
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			st, err := chatserver.NewAdminClient(chatserver.AdminSocket(f.State)).State(ctx)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("chat admin: the server does not answer on its admin socket (is it running?): %w", err), 1)
			}
			if !sameTCPAddr(st.AdminWeb, f.AdminListen) {
				return cli.WithExitCode(fmt.Errorf("chat admin: the running server's admin page is not on %s (it says %q; restart it after changing admin_listen); not printing the link", f.AdminListen, termsafe.Sanitize(st.AdminWeb)), 1)
			}
			hc := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := hc.Get("http://" + f.AdminListen + "/")
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("chat admin: the admin page does not answer on %s (is the server running with admin_listen set?): %w", f.AdminListen, err), 1)
			}
			page, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !bytes.Contains(page, []byte("<title>Chat server admin</title>")) || resp.Header.Get("Content-Security-Policy") == "" {
				return cli.WithExitCode(fmt.Errorf("chat admin: what answers on %s is not the chat server's admin page; not printing the link", f.AdminListen), 1)
			}
			cmd.Printf("http://%s/#%s\n", f.AdminListen, tok)
			return nil
		},
	}
	c.AddCommand(list, approve, roomCmd, web,
		one("refuse", "Refuse a request; the instance does not queue again until forgotten", chatserver.AdminPathRefuse, "refused"),
		one("revoke", "Stop serving an approved instance at once (its store is kept)", chatserver.AdminPathRevoke, "revoked"),
		one("forget", "Let a refused or revoked instance ask again", chatserver.AdminPathForget, "forgot"))
	return c
}

// sameTCPAddr says whether a and b are the same ip and port, written either
// way (127.0.0.1:7444, [::1]:7444).
func sameTCPAddr(a, b string) bool {
	ha, pa, err := net.SplitHostPort(a)
	if err != nil {
		return false
	}
	hb, pb, err := net.SplitHostPort(b)
	if err != nil || pa != pb || pa == "0" {
		return false
	}
	ia, ib := net.ParseIP(ha), net.ParseIP(hb)
	return ia != nil && ia.Equal(ib)
}

func adminAct(cmd *cobra.Command, client func() (*chatserver.AdminClient, error), apath string, a chatserver.AdminAction, done string) error {
	ac, err := client()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	if err := ac.Do(ctx, apath, a); err != nil {
		return cli.WithExitCode(fmt.Errorf("chat admin: %w", err), 1)
	}
	cmd.Println(termsafe.Sanitize(done))
	return nil
}

// printAdminState prints the requests and the instances. Names and
// descriptions are the instances' own text: cleaned before they reach a
// terminal.
func printAdminState(w io.Writer, st chatserver.AdminState) {
	clean := termsafe.Sanitize
	if len(st.Pending) == 0 {
		fmt.Fprintln(w, "no requests waiting")
	} else {
		fmt.Fprintf(w, "%d request(s) waiting (compare the fingerprint with the one its operator sent you):\n", len(st.Pending))
		for _, p := range st.Pending {
			fmt.Fprintf(w, "  %s  %q  from %s, first seen %s\n    fingerprint %s\n", clean(p.ID), clean(p.Name), clean(p.Addr), p.First.Format(time.RFC3339), clean(p.Fingerprint))
			if p.Description != "" {
				fmt.Fprintf(w, "    says: %q\n", clean(p.Description))
			}
			// Never the request's own fingerprint: approve exists so the
			// operator types the one received by another channel.
			fmt.Fprintf(w, "    approve:  lever chat admin approve %s \"<the fingerprint its operator sent you>\" --config ...\n", clean(p.ID))
		}
	}
	fmt.Fprintf(w, "%d shared room(s):\n", len(st.Rooms))
	for _, r := range st.Rooms {
		fmt.Fprintf(w, "  %s  %q\n", clean(r.ID), clean(r.Name))
		for _, m := range r.Members {
			fmt.Fprintf(w, "    %s  agents: %s\n", clean(m.Instance), clean(strings.Join(m.Agents, ", ")))
		}
	}
	fmt.Fprintf(w, "%d instance(s) served:\n", len(st.Members))
	for _, m := range st.Members {
		kind := "approved"
		if m.Pinned {
			kind = "pinned in chat-server.yaml"
		}
		name := ""
		if m.Name != "" {
			name = fmt.Sprintf("  %q", clean(m.Name))
		}
		fmt.Fprintf(w, "  %s%s  (%s)\n    fingerprint %s\n", clean(m.ID), name, kind, clean(m.Fingerprint))
	}
}
