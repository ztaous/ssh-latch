package latch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDuration(t *testing.T) {
	for _, s := range []string{"", "0", "0m", "1m2h", "1m1m", "1.5h", "-1h", "10s", "9999999999999999999h"} {
		if _, err := Duration(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	for s, want := range map[string]time.Duration{"1h30m": 90 * time.Minute, "60m": time.Hour, "2h": 2 * time.Hour} {
		if d, err := Duration(s); err != nil || d != want {
			t.Errorf("%s: %s %v", s, d, err)
		}
	}
}

func FuzzDuration(f *testing.F) {
	f.Add("1h")
	f.Fuzz(func(t *testing.T, s string) {
		if d, err := Duration(s); err == nil && (d <= 0 || d%time.Minute != 0) {
			t.Fatal(d)
		}
	})
}

func TestExpiredBeforeTimerFires(t *testing.T) {
	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	b := broker{ctx: ctx, stop: stop, end: time.Hour, elapsed: func() (time.Duration, error) { return 2 * time.Hour, nil }}
	if id, _ := b.reserve(); id != 0 || !errors.Is(context.Cause(ctx), expired) {
		t.Fatal("late admission")
	}
}

func TestRenewalDeadline(t *testing.T) {
	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	now := 55 * time.Minute
	b := broker{ctx: ctx, stop: stop, end: time.Hour, events: make(chan string, 10), elapsed: func() (time.Duration, error) { return now, nil }}
	b.now()
	b.now()
	if !b.warned || len(b.events) != 1 {
		t.Fatal("missing or duplicate warning")
	}
	b.extend("extend 30m")
	if b.end != 90*time.Minute || b.warned {
		t.Fatal("extension did not reset warning")
	}
	now = 86 * time.Minute
	b.now()
	if !b.warned {
		t.Fatal("second warning missing")
	}
	now = b.end
	b.extend("extend 1h")
	if !errors.Is(context.Cause(ctx), expired) || b.end != now {
		t.Fatal("renewed after expiry")
	}
}
