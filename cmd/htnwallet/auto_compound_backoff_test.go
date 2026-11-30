package main

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet/serialization"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
	"github.com/pkg/errors"
	"google.golang.org/grpc"
)

// TestCompoundBroadcastFailureBackoff pins that a compound refused over the node's rate limit is
// followed by the wait its message announces. It printed "backing off for 30s" and returned at once,
// so the next attempt came with the next tick and ran into the same limit.
func TestCompoundBroadcastFailureBackoff(t *testing.T) {
	for name, test := range map[string]struct {
		err         error
		wantMessage string
		wantBackoff time.Duration
	}{
		// The node's text, as the daemon passes it on.
		"rate limit": {
			errors.New("error submitting transaction: Rejected transaction abc: Compound transaction rate limit " +
				"exceeded for addresses: [hoosat:qq]"),
			"RATE LIMITED", 30 * time.Second,
		},
		"stale inputs": {
			errors.New("error submitting transaction: Rejected transaction abc: output already spent by transaction def"),
			"STALE", 5 * time.Second,
		},
		"anything else": {errors.New("the node is gone"), "the node is gone", 30 * time.Second},
	} {
		message, backoff := compoundBroadcastFailure(test.err)
		if !strings.Contains(message, test.wantMessage) || backoff != test.wantBackoff {
			t.Errorf("%s: got %q and a wait of %s, want a message with %q and a wait of %s",
				name, message, backoff, test.wantMessage, test.wantBackoff)
		}
		// What the message says about the wait is the wait.
		if !strings.Contains(message, backoff.String()) {
			t.Errorf("%s: the message %q does not name its wait of %s", name, message, backoff)
		}
	}
}

type rateLimitedCompoundClient struct {
	pb.HtnwalletdClient
	unsigned   []byte
	broadcasts int
}

func (c *rateLimitedCompoundClient) CreateUnsignedCompoundTransaction(context.Context, *pb.CreateUnsignedCompoundTransactionRequest, ...grpc.CallOption) (*pb.CreateUnsignedCompoundTransactionResponse, error) {
	return &pb.CreateUnsignedCompoundTransactionResponse{UnsignedTransactions: [][]byte{c.unsigned}}, nil
}

func (c *rateLimitedCompoundClient) Broadcast(context.Context, *pb.BroadcastRequest, ...grpc.CallOption) (*pb.BroadcastResponse, error) {
	c.broadcasts++
	return nil, errors.New("error submitting transaction: Rejected transaction abc: " +
		"Compound transaction rate limit exceeded for addresses: [hoosat:qq]")
}

func TestCompoundOnceWaitsAfterRateLimit(t *testing.T) {
	// The stub rejects every broadcast. An empty transaction is enough to exercise
	// the client sequence without requiring a node or any signing keys.
	unsigned, err := serialization.SerializePartiallySignedTransaction(&serialization.PartiallySignedTransaction{
		Tx: &externalapi.DomainTransaction{},
	})
	if err != nil {
		t.Fatal(err)
	}
	conf := &autoCompoundConfig{NetworkFlags: config.NetworkFlags{ActiveNetParams: &dagconfig.MainnetParams}}
	client := &rateLimitedCompoundClient{unsigned: unsigned}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := compoundOnce(conf, client, nil, nil, false)
		if client.broadcasts != 1 {
			t.Fatalf("got %d broadcasts, want 1", client.broadcasts)
		}
		if elapsed := time.Since(start); elapsed < 30*time.Second {
			t.Errorf("rate-limited attempt returned after %s, want at least 30s", elapsed)
		}
		if err != nil {
			t.Errorf("rate-limited attempt returned %v after the backoff", err)
		}
	})
}
