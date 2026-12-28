package main

import (
	"fmt"
	"os"
	"path/filepath"

	"tgbot/internal/managerbot"
	"tgbot/internal/scheduletool"
	"tgbot/internal/sendfile"
	"tgbot/internal/skill"
)

func main() {
	switch filepath.Base(os.Args[0]) {
	case "tgbot-send":
		if len(os.Args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: tgbot-send <workspace-relative-path>")
			os.Exit(2)
		}
		if err := sendfile.Send(os.Getenv("TGBOT_SEND_SOCKET"), os.Args[1]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Fprintln(os.Stdout, "File sent to the owner.")
		return
	case "tgbot-skill":
		if err := skill.Execute(os.Args[1:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	case "tgbot-manager":
		if err := managerbot.Execute(os.Args[1:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	case "tgbot-schedule":
		if err := scheduletool.Execute(os.Args[1:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	root := newRootCommand(os.Stdout)
	root.SetArgs(os.Args[1:])
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
