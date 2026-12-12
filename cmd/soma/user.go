package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/cheetahbyte/soma/internal/server"
)

const userUsage = `usage: soma user <subcommand>
subcommands:
  list
  tokens <name>
  revoke <name> <token-id>
  remove [--purge] <name>`

func userCommand(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, userUsage)
		return 2
	}
	dir, err := root()
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "usage: soma user list")
			return 2
		}
		users, err := server.ListUsers(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "soma:", err)
			return 1
		}
		for _, u := range users {
			fmt.Printf("%s\t%s\n", u.Name, u.Created.UTC().Format(time.RFC3339))
		}
		return 0
	case "tokens":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: soma user tokens <name>")
			return 2
		}
		return userTokensCommand(dir, args[1])
	case "revoke":
		if len(args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: soma user revoke <name> <token-id>")
			return 2
		}
		return userRevokeCommand(dir, args[1], args[2])
	case "remove":
		fs := flag.NewFlagSet("user remove", flag.ContinueOnError)
		purge := fs.Bool("purge", false, "also delete the user's directory")
		// Support both "remove --purge <name>" and "remove <name> --purge".
		var positional []string
		for i := 1; i < len(args); i++ {
			if args[i] == "--purge" || args[i] == "-purge" {
				*purge = true
				continue
			}
			if len(args[i]) > 0 && args[i][0] == '-' {
				if err := fs.Parse(args[i:]); err != nil {
					return 2
				}
				positional = append(positional, fs.Args()...)
				break
			}
			positional = append(positional, args[i])
		}
		if len(positional) != 1 {
			fmt.Fprintln(os.Stderr, "usage: soma user remove [--purge] <name>")
			return 2
		}
		if err := server.RemoveUser(dir, positional[0], *purge); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if *purge {
			fmt.Fprintf(os.Stderr, "Removed user %s and deleted their directory.\n", positional[0])
		} else {
			fmt.Fprintf(os.Stderr, "Removed user %s (data kept at %s).\n", positional[0], server.UserDir(dir, positional[0]))
		}
		return 0
	default:
		fmt.Fprintln(os.Stderr, userUsage)
		return 2
	}
}

func userTokensCommand(dir, name string) int {
	if !server.ValidUsername(name) {
		fmt.Fprintf(os.Stderr, "soma: invalid username %q\n", name)
		return 2
	}
	store, err := server.LoadUsers(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	if _, ok := store.Users[name]; !ok {
		fmt.Fprintf(os.Stderr, "soma: user %q does not exist\n", name)
		return 1
	}
	tokens, err := server.ListTokens(server.UserDir(dir, name))
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	now := time.Now()
	for _, tok := range tokens {
		status := "active"
		if tok.RevokedAt != nil {
			status = "revoked"
		} else if tok.ExpiresAt != nil && !now.Before(*tok.ExpiresAt) {
			status = "expired"
		}
		exp := "-"
		if tok.ExpiresAt != nil {
			exp = tok.ExpiresAt.UTC().Format(time.RFC3339)
		}
		label := tok.Label
		if label == "" {
			label = "-"
		}
		fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\n", tok.ID, tok.Client, label, status, tok.Created.UTC().Format(time.RFC3339), exp)
	}
	return 0
}

func userRevokeCommand(dir, name, tokenID string) int {
	if !server.ValidUsername(name) {
		fmt.Fprintf(os.Stderr, "soma: invalid username %q\n", name)
		return 2
	}
	store, err := server.LoadUsers(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "soma:", err)
		return 1
	}
	if _, ok := store.Users[name]; !ok {
		fmt.Fprintf(os.Stderr, "soma: user %q does not exist\n", name)
		return 1
	}
	if err := server.RevokeToken(server.UserDir(dir, name), tokenID); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "Revoked token %s for user %s.\n", tokenID, name)
	return 0
}
