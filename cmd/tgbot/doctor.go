package main

import (
	"fmt"
	"io"
	"strings"

	"tgbot/internal/doctor"
	"tgbot/internal/supervisor"
)

func runDoctor(configPath string, out io.Writer) error {
	checks := doctor.Run(configPath, func(dataDir string) (int, error) {
		status, err := supervisor.Control(dataDir, "status", "")
		if err != nil {
			return 0, err
		}
		return len(status.Bots), nil
	})
	fails := 0
	for _, c := range checks {
		if c.Level == "FAIL" {
			fails++
		}
		fmt.Fprintf(out, "[%-4s] %-20s %s\n", c.Level, c.Area, strings.TrimSpace(c.Message))
	}
	if fails > 0 {
		return fmt.Errorf("doctor found %d failing check(s)", fails)
	}
	return nil
}
