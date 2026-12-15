package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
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

	// SYNC_DONE is sent before the transaction commits. The room processes
	// one callback at a time, so this barrier waits for both joins.
	rm := env.srv.hub.acquire(s.id, false)
	if rm == nil {
		t.Fatal("joined room not found")
	}
	defer env.srv.hub.release(rm)
	rm.post(func() {})

	lines := make(chan string, 1)
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		syncStatsLoop(ctx, ticks, env.srv.hub, env.srv.DB, slog.New(slog.NewJSONHandler(syncStatsWriter{lines}, nil)))
	}()

	defer func() { cancel(); <-done }()
	readRecord := func(tick int64, wantJoined float64) {
		t.Helper()
		ticks <- time.Unix(tick, 0)
		line := <-lines
		checkSyncStatsRecord(t, line, wantJoined, s)
	}
	readRecord(1, 2)
	if err := viewer.conn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-left:
	case <-time.After(wsTimeout):
		t.Fatal("viewer did not leave")
	}

	rm.post(func() {})
	readRecord(2, 1)
	defer owner.conn.CloseNow() //nolint:errcheck // the remaining owner socket is cleaned up
}

func checkSyncStatsRecord(t *testing.T, line string, wantJoined float64, s sharedDoc) {
	t.Helper()
	var record map[string]any
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		"time":                     true,
		"level":                    true,
		"msg":                      true,
		"open_sockets":             true,
		"joined_sockets":           true,
		"rooms":                    true,
		"joins_in_progress":        true,
		"frames_in":                true,
		"frames_out":               true,
		"queued_bytes":             true,
		"pool_acquired":            true,
		"pool_idle":                true,
		"pool_max":                 true,
		"pool_acquire_count":       true,
		"pool_empty_acquire_count": true,
		"pool_acquire_wait":        true,
	}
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

	if record["msg"] != "sync_stats" || record["joined_sockets"] != wantJoined || record["rooms"] != float64(1) || record["joins_in_progress"] != float64(0) {
		t.Errorf("unexpected record for %v joined sockets: %s", wantJoined, line)
	}
	for _, private := range []string{s.id, s.ownerUser.Username} {
		if strings.Contains(line, private) {
			t.Errorf("sync_stats contains private identifier %q", private)
		}
	}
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

// syncStatsGauges are the counters that must return to rest.
type syncStatsGauges struct{ open, joining, joined, queued int64 }

func readGauges(h *hub) syncStatsGauges {
	return syncStatsGauges{h.stats.open.Load(), h.stats.joining.Load(), h.stats.joined.Load(), h.stats.queued.Load()}
}

// waitGauges waits until the hub's gauges equal want.
func waitGauges(t *testing.T, h *hub, want syncStatsGauges, what string) {
	t.Helper()
	deadline := time.Now().Add(wsTimeout)
	for got := readGauges(h); got != want; got = readGauges(h) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: gauges %+v, want %+v", what, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A join that waits at the join gate counts as joining; when its client
// leaves before it is admitted, joining returns to 0 (#191 with #182's gate).
// joined counts a socket from its SYNC_DONE until it leaves.
func TestSyncStatsJoinCancelledAtGate(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	h := env.srv.hub
	l := defaultSyncLimits
	l.MaxJoins = 1
	h.setLimits(l)
	held, hold := make(chan struct{}), make(chan struct{})
	var holdOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	t.Cleanup(release)
	h.onWrite = func(f []byte) {
		if f[0] == msgSyncDone {
			holdOnce.Do(func() { close(held); <-hold })
		}
	}
	c, _ := env.registered()
	first, second := c.createDoc("First")["id"].(string), c.createDoc("Second")["id"].(string)

	w1, res, err := env.dial(c, first)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	select {
	case <-held:
	case <-time.After(wsTimeout):
		t.Fatal("the first join never reached SYNC_DONE")
	}
	// The first join holds the only slot while its SYNC_DONE is written: it
	// counts as joined already.
	waitGauges(t, h, syncStatsGauges{open: 1, joined: 1}, "first join at SYNC_DONE")
	w2, res, err := env.dial(c, second)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	waitGauges(t, h, syncStatsGauges{open: 2, joining: 1, joined: 1}, "second join at the gate")
	if err := w2.conn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatal(err)
	}
	waitGauges(t, h, syncStatsGauges{open: 1, joined: 1}, "second join cancelled at the gate")

	release()
	if !readFrames(w1).untilSyncDone(t, wsTimeout) {
		t.Fatal("the first join got no SYNC_DONE")
	}
	w1.conn.CloseNow() //nolint:errcheck // the test ends the first socket
	waitGauges(t, h, syncStatsGauges{}, "every socket closed")
	if h.stats.framesOut.Load() == 0 {
		t.Error("framesOut does not count the SYNC_DONE that was written")
	}
}

// A client that stops reading is dropped at the queue cap; the bytes queued
// for it leave queued_bytes with it, so the gauges return to 0 once every
// socket is closed.
func TestSyncStatsQueueBalancedAfterSlowClientDropped(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	h := env.srv.hub
	l := defaultSyncLimits
	l.MaxQueued = 1 << 20
	h.setLimits(l)
	s := env.sharedDoc()
	writer, _, _ := env.join(s.owner, s.id)
	stuck, _, _ := env.join(s.viewer, s.id) // never reads until it is dropped
	waitGauges(t, h, syncStatsGauges{open: 2, joined: 2}, "both joined")

	payload := strings.Repeat("u", 256<<10)
	const n = 64 // 16 MiB: past the cap and the loopback buffers
	for i := uint32(1); i <= n; i++ {
		writer.send(updateFrame(i, payload))
		writer.expectAck(i)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
	defer cancel()
	for {
		if _, _, err := stuck.conn.Read(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("the stuck client was not dropped")
			}
			break
		}
	}
	waitGauges(t, h, syncStatsGauges{open: 1, joined: 1}, "stuck client dropped")
	writer.conn.CloseNow() //nolint:errcheck // the test ends the writer socket
	waitGauges(t, h, syncStatsGauges{}, "every socket closed")
}
