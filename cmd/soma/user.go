package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/cheetahbyte/soma/server"
)

const userUsage = `usage: soma user <subcommand>
subcommands:
  add <name>
  list
  rotate-token <name>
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
	case "add":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: soma user add <name>")
			return 2
		}
		tok, err := server.AddUser(dir, args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "Added user %s. Save this token; it will not be shown again:\n", args[1])
		fmt.Println(tok)
		return 0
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
	case "rotate-token":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: soma user rotate-token <name>")
			return 2
		}
		tok, err := server.RotateUserToken(dir, args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "Rotated token for user %s. Save this token; it will not be shown again:\n", args[1])
		fmt.Println(tok)
		return 0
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
