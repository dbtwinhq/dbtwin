package main

import (
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/dbtwinhq/dbtwin/internal/branch"
)

// printReady tells the user how to connect to a new or reset branch.
func printReady(b branch.Info) {
	fmt.Printf("branch %s is ready\n", b.Name)
	fmt.Printf("  host:     %s\n", b.Host)
	fmt.Printf("  port:     %d\n", b.Port)
	fmt.Printf("  user:     %s\n", b.User)
	fmt.Printf("  password: %s   (shown only now: dbtwin doesn't keep it)\n", b.Password)
	// the user only logs in over SSL, so the command asks for it
	fmt.Printf("  connect:  mysql -h %s -P %d -u %s -p --ssl-mode=REQUIRED\n", b.Host, b.Port, b.User)
}

// printList prints main and every branch with its disk usage, port and data date,
// then how many branches there are out of limit (0 = no limit).
func printList(infos []branch.Info, limit int) {
	fmt.Printf("%-12s %-8s %-16s %s\n", "BRANCH", "USED", "PORT", "DATA FROM")
	count := 0 // branches only: main never counts toward the limit
	for _, b := range infos {
		name := b.Name
		if b.Main {
			name = "(main)"
		} else {
			count++
		}

		// e.g. 127.0.0.1:41235, or "not running" if MySQL is stopped
		port := "not running"
		if b.Status == branch.Running {
			port = net.JoinHostPort(b.Host, strconv.Itoa(b.Port))
		}
		fmt.Printf("%-12s %-8s %-16s %s\n", name, b.Used, port, formatDataDate(b.DataFrom))
	}

	// e.g. "3 of 20 branches", or "3 branches (no limit)"
	if limit > 0 {
		fmt.Printf("\n%d of %d branches\n", count, limit)
	} else {
		fmt.Printf("\n%d branches (no limit)\n", count)
	}
}

// formatDataDate shows a data date as a short local time like 2026-11-23 03:00.
// No date shows as "unknown".
func formatDataDate(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.Local().Format("2006-01-02 15:04")
}
