package server

import (
	"testing"
	"time"
)

func TestOldCursorKeepsPendingRecentHandoff(t *testing.T) {
	for _, tc := range []struct {
		name     string
		evict    bool
		wantTick int
	}{
		{name: "recent deadline", wantTick: 32},
		{name: "old recheck after eviction", evict: true, wantTick: 54},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := newRecentTestNode()
			s := newRescanTestServer(t, node, 6500, 22000)
			collectRecentAt(t, s, node, -32*time.Second)
			collectRecentAt(t, s, node, 0)
			s.nextRescanIndex = 16000
			s.rescanRoundEnd = 23000
			if err := s.keysFile.SetLastUsedExternalIndex(8500); err != nil {
				t.Fatal(err)
			}

			address := rescanTestAddress(external, 5050)
			var discovered int
			for tick := 2; tick <= 56; tick += 2 {
				switch {
				case !tc.evict && tick == 2:
					node.pay(address)
				case tc.evict && tick == 22:
					node.clearCache() // The old cursor checks and caches a fresh negative.
				case tc.evict && tick == 24:
					node.pay(address)
				}
				setRecentTestTime(s, node, time.Duration(tick)*time.Second)
				mustTick(t, s)
				if discovered == 0 && s.addressSet[address] != nil {
					discovered = tick
				}
			}
			if discovered != tc.wantTick {
				t.Errorf("first discovery at %ds (0 means never), want %ds", discovered, tc.wantTick)
			}
		})
	}
}

// A batch that leaves the recent window during a slow poll's verification hands off both deadlines: the
// poll's next time finds a coin at an address the node checked early, and the verification deadline one
// at an address it checked late, past that check's cache entry.
func TestHandoffKeepsSlowPollDeadlines(t *testing.T) {
	for _, tc := range []struct {
		name     string
		check    time.Duration
		wantTick int
	}{
		{name: "early check", check: 0, wantTick: 32},
		{name: "late check", check: 4 * time.Second, wantTick: 36},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := newRecentTestNode()
			s := newRescanTestServer(t, node, 6500, 22000)
			collectRecentAt(t, s, node, -32*time.Second)
			node.asked()

			// Slow poll at t=0. Batch 5000 is the first batch polled: the node checks
			// its addresses at tc.check and the reply arrives at t=5.
			node.setCheckTime(recentTestEpoch.Add(tc.check))
			s.now = func() time.Time {
				node.mu.Lock()
				defer node.mu.Unlock()
				if node.calls == 0 {
					return recentTestEpoch
				}
				return recentTestEpoch.Add(5 * time.Second)
			}
			mustCollectRecent(t, s)
			poll := s.recentBatchPolls[5000]
			if !poll.next.Equal(recentTestEpoch.Add(32*time.Second)) || !poll.verifyUntil.After(recentTestEpoch.Add(34*time.Second)) {
				t.Fatalf("setup: batch 5000 poll = %+v, want next 32 s and verifyUntil past 34 s", poll)
			}

			address := rescanTestAddress(external, 5050)
			node.pay(address) // after the node's negative, which it serves for 30 s
			s.nextRescanIndex = 16000
			s.rescanRoundEnd = 23000
			if err := s.keysFile.SetLastUsedExternalIndex(8500); err != nil { // batch 5000 leaves the window
				t.Fatal(err)
			}
			var discovered int
			for tick := 6; tick <= 60; tick += 2 {
				setRecentTestTime(s, node, time.Duration(tick)*time.Second)
				mustTick(t, s)
				if discovered == 0 && s.addressSet[address] != nil {
					discovered = tick
				}
			}
			if discovered != tc.wantTick {
				t.Errorf("first discovery at %ds (0 means never), want %ds: the first tick after the negative expired",
					discovered, tc.wantTick)
			}
		})
	}
}

// A poll made during a slow poll's verification keeps the pending poll time, and a batch that leaves the
// recent window hands off both pending deadlines, whichever comes first.
func TestHandoffKeepsDeadlinesAfterVerificationPolls(t *testing.T) {
	for _, tc := range []struct {
		name     string
		check    time.Duration // when the node checks the target during the slow poll at t=0..10
		leaveAt  int           // the first tick after the batch leaves the recent window
		wantTick int
	}{
		// The node checks the target at t=0. A verification poll at t=12 gets the cached negative.
		{name: "early verification poll", check: 0, leaveAt: 14, wantTick: 32},
		// The node checks the target at t=9. The due poll at t=32 gets the cached negative and moves the
		// poll time to t=64; the verification deadline, just after t=40, comes first: the t=42 tick.
		{name: "verification deadline before poll time", check: 9 * time.Second, leaveAt: 34, wantTick: 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := newRecentTestNode()
			// A long rescan round keeps the old cursor away from batch 5000 for the whole test.
			s := newRescanTestServer(t, node, 6500, 60000)
			collectRecentAt(t, s, node, -32*time.Second)

			node.setCheckTime(recentTestEpoch.Add(tc.check))
			s.now = func() time.Time {
				node.mu.Lock()
				defer node.mu.Unlock()
				if node.calls == 0 {
					return recentTestEpoch
				}
				return recentTestEpoch.Add(10 * time.Second)
			}
			node.asked()
			mustCollectRecent(t, s)
			address := rescanTestAddress(external, 5050)
			node.pay(address) // after the node's negative, which it serves for 30 s
			s.nextRescanIndex = 16000
			s.rescanRoundEnd = 61000

			var discovered int
			for tick := 12; tick <= 70; tick += 2 {
				if tick == tc.leaveAt {
					if err := s.keysFile.SetLastUsedExternalIndex(8500); err != nil { // batch 5000 leaves the window
						t.Fatal(err)
					}
				}
				setRecentTestTime(s, node, time.Duration(tick)*time.Second)
				mustTick(t, s)
				if discovered == 0 && s.addressSet[address] != nil {
					discovered = tick
				}
			}
			if discovered != tc.wantTick {
				t.Errorf("first discovery at %ds (0 means never), want %ds", discovered, tc.wantTick)
			}
		})
	}
}
