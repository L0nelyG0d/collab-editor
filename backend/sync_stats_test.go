package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type syncStatsWriter struct{ lines chan string }

func (w syncStatsWriter) Write(p []byte) (int, error) {
	w.lines <- string(bytes.TrimSpace(p))
	return len(p), nil
}

func TestSyncStatsJoinLeave(t *testing.T) {
	env := newTestEnv(t)
	s := env.sharedDoc()
	left := make(chan struct{}, 1)
	env.srv.hub.onConnLeft = func() { left <- struct{}{} }
	owner, _, _ := env.join(s.owner, s.id)
	viewer, _, _ := env.join(s.viewer, s.id)
	if got := env.srv.hub.stats.joined.Load(); got != 2 {
		t.Fatalf("joined after owner and viewer join = %d", got)
	}
	if err := viewer.conn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-left:
	case <-time.After(wsTimeout):
		t.Fatal("viewer did not leave")
	}
	if got := env.srv.hub.stats.joined.Load(); got != 1 {
		t.Fatalf("joined after viewer leaves = %d", got)
	}
	lines := make(chan string, 1)
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		syncStatsLoop(ctx, ticks, env.srv.hub, env.srv.DB, slog.New(slog.NewJSONHandler(syncStatsWriter{lines}, nil)))
	}()
	ticks <- time.Unix(1, 0)
	line := <-lines
	cancel()
	<-done
	var record map[string]any
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"time": true, "level": true, "msg": true, "open_sockets": true, "joined_sockets": true, "rooms": true, "joins_in_progress": true, "frames_in": true, "frames_out": true, "queued_bytes": true, "pool_acquired": true, "pool_idle": true, "pool_max": true, "pool_acquire_count": true, "pool_empty_acquire_count": true, "pool_acquire_wait": true}
	for key := range record {
		if !allowed[key] {
			t.Errorf("unexpected sync_stats field %q", key)
		}
	}
	for key := range allowed {
		if _, ok := record[key]; !ok {
			t.Errorf("sync_stats missing %s", key)
		}
	}
	if record["joined_sockets"] != float64(1) || record["rooms"] != float64(1) {
		t.Fatalf("counts after leave = joined %v rooms %v", record["joined_sockets"], record["rooms"])
	}
	for _, private := range []string{s.id, s.ownerUser.Username} {
		if strings.Contains(line, private) {
			t.Fatalf("sync_stats contains private identifier %q: %s", private, line)
		}
	}
	defer owner.conn.CloseNow() //nolint:errcheck // the remaining owner socket is cleaned up
}

func TestSyncStatsFakeClockAndPrivacy(t *testing.T) {
	h := newHub(nil)
	h.stats.open.Store(2)
	h.stats.joined.Store(1) // two have joined; one has since left
	h.stats.framesIn.Store(4)
	h.stats.framesOut.Store(7)
	h.stats.queued.Store(123)
	// Room keys deliberately contain identifiers; none may enter the record.
	h.rooms["document-id-secret"] = &room{id: "document-id-secret"}
	lines := make(chan string, 2)
	logger := slog.New(slog.NewJSONHandler(syncStatsWriter{lines}, nil))
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); syncStatsLoop(ctx, ticks, h, nil, logger) }()

	for i := 0; i < 2; i++ {
		wantIn, wantOut := 4, 7
		if i == 1 {
			wantIn, wantOut = 0, 0
		}
		ticks <- time.Unix(int64(i+1), 0) // fake clock advances by one interval
		line := <-lines
		for _, field := range []string{`"msg":"sync_stats"`, `"open_sockets":2`, `"joined_sockets":1`, `"rooms":1`, `"joins_in_progress":0`, fmt.Sprintf(`"frames_in":%d`, wantIn), fmt.Sprintf(`"frames_out":%d`, wantOut), `"queued_bytes":123`} {
			if !strings.Contains(line, field) {
				t.Fatalf("record missing %s: %s", field, line)
			}
		}
		if strings.Contains(line, "document-id-secret") || strings.Contains(line, "user-id-secret") {
			t.Fatalf("record contains an identifier: %s", line)
		}
	}
	cancel()
	<-done
}

func TestSyncStatsIntervalFromEnv(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
		bad   bool
	}{
		{"", defaultSyncStatsInterval, false}, {"5s", 5 * time.Second, false}, {"0s", 0, true}, {"bad", 0, true},
	} {
		got, err := syncStatsIntervalFromEnv(func(string) string { return tc.value })
		if (err != nil) != tc.bad || got != tc.want {
			t.Fatalf("%q: got %s, %v", tc.value, got, err)
		}
	}
}
