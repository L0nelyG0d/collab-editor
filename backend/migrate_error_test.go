package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// migrateChildEnv makes the test binary run main() as `server migrate`
// (TestMigrateFailureLogHidesConnectionDetails starts it as a child process).
const migrateChildEnv = "COLLAB_TEST_MIGRATE_CHILD"

// TestMigrateFailureLogHidesConnectionDetails runs the real `server migrate`
// against URLs that cannot be parsed or reached and checks that its log names
// neither the database host, nor the user, the password or the database
// (#299): the migrate Job's log is read by operators and kept by log
// shippers, and pgx writes host, user and database into its errors.
func TestMigrateFailureLogHidesConnectionDetails(t *testing.T) {
	if os.Getenv(migrateChildEnv) == "1" {
		os.Args = []string{"server", "migrate"}
		main()
		os.Exit(0)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	const (
		user     = "owner299user"
		password = "pw299secret"
		database = "db299name"
	)
	cases := []struct {
		name, url, host string
	}{
		// pgx: cannot parse `postgres://owner299user:xxxxx@...`
		{"unparsable", fmt.Sprintf("postgres://%s:%s@rds299host.example:notaport/%s", user, password, database), "rds299host"},
		// pgx: failed to connect to `user=owner299user database=db299name`: 127.0.0.1:port (localhost): dial error
		{"unreachable", fmt.Sprintf("postgres://%s:%s@localhost:%d/%s?connect_timeout=5&sslmode=disable", user, password, closedPort, database), "localhost"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMigrateFailureLogHidesConnectionDetails$") //nolint:gosec // the test binary itself
			cmd.Env = append(os.Environ(), migrateChildEnv+"=1", "DATABASE_URL="+c.url)
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			err := cmd.Run()
			if err == nil {
				t.Fatalf("migrate succeeded against %s; output:\n%s", c.name, out.String())
			}
			log := out.String()
			if !strings.Contains(log, `"msg":"migrate failed"`) {
				t.Fatalf("no migrate failed record; output:\n%s", log)
			}
			for _, secret := range []string{c.host, user, password, database, "127.0.0.1", "[::1]"} {
				if strings.Contains(log, secret) {
					t.Errorf("the migrate failure log holds %q; output:\n%s", secret, log)
				}
			}
		})
	}
}
