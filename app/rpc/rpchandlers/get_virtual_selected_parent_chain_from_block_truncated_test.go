package rpchandlers

import (
	"math"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/testapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/testutils"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
)

func callVSPCResponse(
	t *testing.T,
	ctx *rpccontext.Context,
	startHash string,
	includeAcceptedTxIDs bool,
	maxAdded uint64,
) *appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage {
	t.Helper()
	req := appmessage.NewGetVirtualSelectedParentChainFromBlockRequestMessage(startHash, includeAcceptedTxIDs)
	req.MaxAddedChainBlocks = maxAdded
	raw, err := HandleGetVirtualSelectedParentChainFromBlock(ctx, nil, req)
	if err != nil {
		t.Fatalf("HandleGetVirtualSelectedParentChainFromBlock: %+v", err)
	}
	resp := raw.(*appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage)
	if resp.Error != nil {
		t.Fatalf("HandleGetVirtualSelectedParentChainFromBlock RPC error: %s", resp.Error.Message)
	}
	return resp
}

// TestVirtualSelectedParentChainTruncatedFlag pins boundary semantics of response.Truncated:
// true only when more added chain blocks exist past the effective limit, false on exact-limit
// matches and unlimited calls, and safe against uint64 overflow at math.MaxUint64.
func TestVirtualSelectedParentChainTruncatedFlag(t *testing.T) {
	const chainLength = 20
	zeroHash := (&externalapi.DomainHash{}).String()

	tests := []struct {
		name          string
		requested     uint64
		nodeMaximum   uint64
		wantAdded     int
		wantTruncated bool
	}{
		{name: "unlimited", requested: 0, nodeMaximum: 0, wantAdded: 20, wantTruncated: false},
		{name: "request_below_chain", requested: 19, nodeMaximum: 0, wantAdded: 19, wantTruncated: true},
		{name: "request_exact_chain", requested: 20, nodeMaximum: 0, wantAdded: 20, wantTruncated: false},
		{name: "request_above_chain", requested: 25, nodeMaximum: 0, wantAdded: 20, wantTruncated: false},
		{name: "node_cap_below_chain", requested: 0, nodeMaximum: 10, wantAdded: 10, wantTruncated: true},
		{name: "node_cap_exact_chain", requested: 0, nodeMaximum: 20, wantAdded: 20, wantTruncated: false},
		{name: "node_cap_above_chain", requested: 0, nodeMaximum: 21, wantAdded: 20, wantTruncated: false},
		{name: "node_cap_wins_truncated", requested: 25, nodeMaximum: 12, wantAdded: 12, wantTruncated: true},
		{name: "request_wins_truncated", requested: 7, nodeMaximum: 12, wantAdded: 7, wantTruncated: true},
		{name: "max_uint64_no_overflow", requested: math.MaxUint64, nodeMaximum: 0, wantAdded: 20, wantTruncated: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.RPCMaxChainBlocks = tc.nodeMaximum
			fakeConsensus := newLongChainConsensus(chainLength)
			ctx := &rpccontext.Context{Config: cfg, Domain: longChainDomain{consensus: fakeConsensus}}

			resp := callVSPCResponse(t, ctx, zeroHash, false, tc.requested)
			if len(resp.AddedChainBlockHashes) != tc.wantAdded {
				t.Fatalf("got %d added blocks, want %d", len(resp.AddedChainBlockHashes), tc.wantAdded)
			}
			if resp.Truncated != tc.wantTruncated {
				t.Fatalf("got Truncated=%v, want %v", resp.Truncated, tc.wantTruncated)
			}
		})
	}
}

// TestVirtualSelectedParentChainStopOnNotTruncated verifies that a client stopping when
// Truncated is false reads the complete chain in ceil(N/limit) requests with no trailing
// empty round-trip, even when N is an exact multiple of the cap.
func TestVirtualSelectedParentChainStopOnNotTruncated(t *testing.T) {
	zeroHash := (&externalapi.DomainHash{}).String()
	cases := []struct {
		chainLength int
		nodeCap     uint64
		wantPages   int
	}{
		{chainLength: 10, nodeCap: 5, wantPages: 2},
		{chainLength: 11, nodeCap: 5, wantPages: 3},
		{chainLength: 5, nodeCap: 5, wantPages: 1},
		{chainLength: 0, nodeCap: 5, wantPages: 1},
	}

	for _, tc := range cases {
		cfg := config.DefaultConfig()
		cfg.RPCMaxChainBlocks = tc.nodeCap
		fakeConsensus := newLongChainConsensus(tc.chainLength)
		ctx := &rpccontext.Context{Config: cfg, Domain: longChainDomain{consensus: fakeConsensus}}

		var collected []string
		startHash := zeroHash
		pages := 0
		for {
			resp := callVSPCResponse(t, ctx, startHash, false, 0)
			pages++
			collected = append(collected, resp.AddedChainBlockHashes...)
			if !resp.Truncated {
				break
			}
			if len(resp.AddedChainBlockHashes) == 0 {
				t.Fatalf("Truncated=true with empty AddedChainBlockHashes")
			}
			startHash = resp.AddedChainBlockHashes[len(resp.AddedChainBlockHashes)-1]
		}

		if pages != tc.wantPages {
			t.Fatalf("chain=%d cap=%d: made %d requests, want %d", tc.chainLength, tc.nodeCap, pages, tc.wantPages)
		}
		if len(collected) != tc.chainLength {
			t.Fatalf("chain=%d cap=%d: collected %d hashes, want %d", tc.chainLength, tc.nodeCap, len(collected), tc.chainLength)
		}
		for i, want := range fakeConsensus.chain {
			if collected[i] != want.String() {
				t.Fatalf("chain=%d cap=%d index %d: got %s, want %s", tc.chainLength, tc.nodeCap, i, collected[i], want)
			}
		}
	}
}

// reorgPathConsensus answers every start with the same removed and added chain blocks.
type reorgPathConsensus struct {
	externalapi.Consensus
	removed, added []*externalapi.DomainHash
}

func (c *reorgPathConsensus) GetVirtualSelectedParentChainFromBlockWithLimit(_ *externalapi.DomainHash,
	maxAdded, _ uint64,
) (*externalapi.SelectedChainPath, error) {
	added := c.added
	if maxAdded != 0 && uint64(len(added)) > maxAdded {
		added = added[:maxAdded]
	}
	return &externalapi.SelectedChainPath{Removed: c.removed, Added: added}, nil
}

type reorgPathDomain struct {
	domain.Domain
	consensus *reorgPathConsensus
}

func (d reorgPathDomain) Consensus() externalapi.Consensus { return d.consensus }

// TestVirtualSelectedParentChainTruncatedCountsOnlyAdded pins that removed chain blocks do not count
// towards the limit: after a reorg a response that removes more blocks than the limit and adds no
// more than it is complete, including one that removes blocks and adds none.
func TestVirtualSelectedParentChainTruncatedCountsOnlyAdded(t *testing.T) {
	hashes := newLongChainConsensus(20).chain
	zeroHash := (&externalapi.DomainHash{}).String()
	const limit = 2

	tests := []struct {
		name           string
		removed, added int
		wantAdded      int
		wantTruncated  bool
	}{
		{name: "removes more than the limit, adds fewer", removed: 5, added: 1, wantAdded: 1, wantTruncated: false},
		{name: "removes more than the limit, adds the limit", removed: 5, added: 2, wantAdded: 2, wantTruncated: false},
		{name: "removes blocks, adds none", removed: 3, added: 0, wantAdded: 0, wantTruncated: false},
		{name: "removes blocks, adds more than the limit", removed: 3, added: 5, wantAdded: 2, wantTruncated: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fakeConsensus := &reorgPathConsensus{removed: hashes[:test.removed], added: hashes[10 : 10+test.added]}
			ctx := &rpccontext.Context{Config: config.DefaultConfig(), Domain: reorgPathDomain{consensus: fakeConsensus}}

			resp := callVSPCResponse(t, ctx, zeroHash, false, limit)
			if len(resp.RemovedChainBlockHashes) != test.removed || len(resp.AddedChainBlockHashes) != test.wantAdded ||
				resp.Truncated != test.wantTruncated {
				t.Fatalf("got %d removed, %d added, truncated %t; want %d, %d, %t", len(resp.RemovedChainBlockHashes),
					len(resp.AddedChainBlockHashes), resp.Truncated, test.removed, test.wantAdded, test.wantTruncated)
			}
		})
	}
}

type truncatedTestDomain struct {
	domain.Domain
	consensus testapi.TestConsensus
}

func (d truncatedTestDomain) Consensus() externalapi.Consensus { return d.consensus }

// TestVirtualSelectedParentChainTruncatedWithRealConsensus verifies Truncated and
// AcceptedTransactionIDs trimming against a real consensus DAG so the limit+1 probe block
// is never leaked into AddedChainBlockHashes or AcceptedTransactionIDs.
func TestVirtualSelectedParentChainTruncatedWithRealConsensus(t *testing.T) {
	testutils.ForAllNets(t, true, func(t *testing.T, consensusConfig *consensus.Config) {
		factory := consensus.NewFactory()
		tc, teardown, err := factory.NewTestConsensus(consensusConfig, "TestVSPCTruncatedReal")
		if err != nil {
			t.Fatalf("NewTestConsensus: %+v", err)
		}
		defer teardown(false)

		parent := consensusConfig.GenesisHash
		var chain []*externalapi.DomainHash
		for range 6 {
			hash, _, err := tc.AddBlock([]*externalapi.DomainHash{parent}, nil, nil)
			if err != nil {
				t.Fatalf("AddBlock: %+v", err)
			}
			chain = append(chain, hash)
			parent = hash
		}

		cfg := config.DefaultConfig()
		cfg.ActiveNetParams = &consensusConfig.Params
		cfg.RPCMaxChainBlocks = 3
		ctx := &rpccontext.Context{Config: cfg, Domain: truncatedTestDomain{consensus: tc}}

		// Page 1: blocks 0..2, more remain -> Truncated must be true, and AcceptedTransactionIDs must have length 3.
		page1 := callVSPCResponse(t, ctx, consensusConfig.GenesisHash.String(), true, 0)
		if !page1.Truncated {
			t.Fatalf("page 1: got Truncated=false, want true")
		}
		if len(page1.AddedChainBlockHashes) != 3 || len(page1.AcceptedTransactionIDs) != 3 {
			t.Fatalf("page 1: got %d added and %d acceptedTxIDs, want 3 and 3",
				len(page1.AddedChainBlockHashes), len(page1.AcceptedTransactionIDs))
		}

		// Page 2: blocks 3..5 (exact multiple of cap) -> Truncated must be false, no extra page needed.
		page2 := callVSPCResponse(t, ctx, page1.AddedChainBlockHashes[2], true, 0)
		if page2.Truncated {
			t.Fatalf("page 2 (exact cap at tip): got Truncated=true, want false")
		}
		if len(page2.AddedChainBlockHashes) != 3 || len(page2.AcceptedTransactionIDs) != 3 {
			t.Fatalf("page 2: got %d added and %d acceptedTxIDs, want 3 and 3",
				len(page2.AddedChainBlockHashes), len(page2.AcceptedTransactionIDs))
		}

		joined := append(append([]string{}, page1.AddedChainBlockHashes...), page2.AddedChainBlockHashes...)
		for i, want := range chain {
			if joined[i] != want.String() {
				t.Fatalf("joined[%d] = %s, want %s", i, joined[i], want)
			}
		}
	})
}
