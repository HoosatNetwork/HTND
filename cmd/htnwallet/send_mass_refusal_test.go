package main

import (
	"context"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/keys"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/utils"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
	"github.com/pkg/errors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type massRefusingClient struct {
	pb.HtnwalletdClient
	t          *testing.T
	refusal    error
	creates    int
	broadcasts int
}

func (c *massRefusingClient) CreateUnsignedTransactions(context.Context, *pb.CreateUnsignedTransactionsRequest, ...grpc.CallOption) (*pb.CreateUnsignedTransactionsResponse, error) {
	c.creates++
	if c.creates > 1 {
		c.t.Fatal("asked the daemon again after it refused the send for its mass")
	}
	return nil, c.refusal
}

func (c *massRefusingClient) Broadcast(context.Context, *pb.BroadcastRequest, ...grpc.CallOption) (*pb.BroadcastResponse, error) {
	c.broadcasts++
	return &pb.BroadcastResponse{}, nil
}

// TestSendAndVoteStopOnMassRefusal pins that send and vote return the daemon's over-mass refusal
// after one request, from a current daemon (reason in the status) and an older one (bare message).
func TestSendAndVoteStopOnMassRefusal(t *testing.T) {
	const message = "the transaction spends 28 inputs and would have a mass of 134687, over the standard limit of 100000. Consolidate"
	refusals := map[string]error{
		"current daemon": utils.StandardMassRPCError(errors.New(message)),
		"older daemon":   status.Error(codes.Unknown, message),
	}
	network := config.NetworkFlags{ActiveNetParams: &dagconfig.MainnetParams}
	commands := map[string]func(pb.HtnwalletdClient) error{
		"send": func(daemon pb.HtnwalletdClient) error {
			return sendWithClient(&sendConfig{ToAddress: "unused", SendAmount: "135", NetworkFlags: network}, &keys.File{}, daemon)
		},
		"vote": func(daemon pb.HtnwalletdClient) error {
			return voteWithClient(&voteConfig{PollID: "poll", Votes: []int{0}, NetworkFlags: network}, &keys.File{}, daemon)
		},
	}
	for command, run := range commands {
		for daemonKind, refusal := range refusals {
			t.Run(command+"/"+daemonKind, func(t *testing.T) {
				daemon := &massRefusingClient{t: t, refusal: refusal}
				err := run(daemon)
				if status.Convert(err).Message() != message {
					t.Fatalf("%s returned %v, want the daemon's refusal", command, err)
				}
				if daemon.creates != 1 || daemon.broadcasts != 0 {
					t.Errorf("%s made %d requests and %d broadcasts, want 1 and 0", command, daemon.creates, daemon.broadcasts)
				}
			})
		}
	}
}
