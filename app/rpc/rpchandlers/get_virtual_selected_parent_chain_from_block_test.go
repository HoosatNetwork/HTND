package rpchandlers

import (
	"encoding/binary"
	"reflect"
	"strings"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/testapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/consensushashing"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/testutils"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
)

// longChainConsensus has a selected parent chain of chainLength blocks over the start hash.
type longChainConsensus struct {
	externalapi.Consensus
	chain []*externalapi.DomainHash

	// maxRemoved is the limit of the last call
	maxRemoved uint64
}

func newLongChainConsensus(chainLength int) *longChainConsensus {
	chain := make([]*externalapi.DomainHash, chainLength)
	for i := range chain {
		var hash [externalapi.DomainHashSize]byte
		binary.BigEndian.PutUint64(hash[:], uint64(i+1))
		chain[i] = externalapi.NewDomainHashFromByteArray(&hash)
	}
	return &longChainConsensus{chain: chain}
}

func (c *longChainConsensus) above(blockHash *externalapi.DomainHash) []*externalapi.DomainHash {
	for i, hash := range c.chain {
		if hash.Equal(blockHash) {
			return c.chain[i+1:]
		}
	}
	return c.chain
}

func (c *longChainConsensus) GetVirtualSelectedParentChainFromBlock(blockHash *externalapi.DomainHash,
) (*externalapi.SelectedChainPath, error) {
	return &externalapi.SelectedChainPath{Added: c.above(blockHash)}, nil
}

func (c *longChainConsensus) GetVirtualSelectedParentChainFromBlockWithLimit(blockHash *externalapi.DomainHash,
	maxAdded, maxRemoved uint64,
) (*externalapi.SelectedChainPath, error) {
	c.maxRemoved = maxRemoved
	added := c.above(blockHash)
	if maxAdded != 0 && uint64(len(added)) > maxAdded {
		added = added[:maxAdded]
	}
	return &externalapi.SelectedChainPath{Added: added}, nil
}

type longChainDomain struct {
	domain.Domain
	consensus *longChainConsensus
}

func (d longChainDomain) Consensus() externalapi.Consensus { return d.consensus }

func addedChainBlocks(t *testing.T, context *rpccontext.Context,
	request *appmessage.GetVirtualSelectedParentChainFromBlockRequestMessage,
) []string {
	t.Helper()
	response, err := HandleGetVirtualSelectedParentChainFromBlock(context, nil, request)
	if err != nil {
		t.Fatalf("HandleGetVirtualSelectedParentChainFromBlock: %+v", err)
	}
	chainResponse := response.(*appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage)
	if chainResponse.Error != nil {
		t.Fatalf("HandleGetVirtualSelectedParentChainFromBlock: %s", chainResponse.Error.Message)
	}
	return chainResponse.AddedChainBlockHashes
}

// TestVirtualSelectedParentChainIsReadInBoundedResponses pins that with the default configuration a
// request that names no limit gets a bounded number of chain blocks, and that a client which goes on
// from the last one it got reads the whole chain without a gap.
func TestVirtualSelectedParentChainIsReadInBoundedResponses(t *testing.T) {
	const defaultMaximum = 10_000
	fakeConsensus := newLongChainConsensus(2*defaultMaximum + 5)
	context := &rpccontext.Context{Config: config.DefaultConfig(), Domain: longChainDomain{consensus: fakeConsensus}}

	var read []string
	startHash := (&externalapi.DomainHash{}).String()
	for {
		added := addedChainBlocks(t, context,
			appmessage.NewGetVirtualSelectedParentChainFromBlockRequestMessage(startHash, false))
		if len(added) > defaultMaximum {
			t.Fatalf("got %d added chain blocks in one response, want at most %d", len(added), defaultMaximum)
		}
		if len(added) == 0 {
			break
		}
		read = append(read, added...)
		startHash = added[len(added)-1]
	}

	if len(read) != len(fakeConsensus.chain) {
		t.Fatalf("read %d chain blocks, want %d", len(read), len(fakeConsensus.chain))
	}
	for i, hash := range fakeConsensus.chain {
		if read[i] != hash.String() {
			t.Fatalf("chain block %d: got %s, want %s", i, read[i], hash)
		}
	}
}

type realConsensusDomain struct {
	domain.Domain
	consensus testapi.TestConsensus
}

func (d realConsensusDomain) Consensus() externalapi.Consensus { return d.consensus }

func newVSPCContext(consensusConfig *consensus.Config, tc testapi.TestConsensus, nodeCap uint64) *rpccontext.Context {
	cfg := config.DefaultConfig()
	cfg.ActiveNetParams = &consensusConfig.Params
	cfg.RPCMaxChainBlocks = nodeCap
	return &rpccontext.Context{
		Config: cfg,
		Domain: realConsensusDomain{consensus: tc},
	}
}

func callVSPC(
	t *testing.T,
	ctx *rpccontext.Context,
	startHash string,
	includeAcceptedTxIDs bool,
	maxAdded uint64,
) *appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage {
	t.Helper()
	req := appmessage.NewGetVirtualSelectedParentChainFromBlockRequestMessage(startHash, includeAcceptedTxIDs)
	req.MaxAddedChainBlocks = maxAdded
	resp, err := HandleGetVirtualSelectedParentChainFromBlock(ctx, nil, req)
	if err != nil {
		t.Fatalf("HandleGetVirtualSelectedParentChainFromBlock: %+v", err)
	}
	return resp.(*appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage)
}

func testCoinbaseData(tag byte) *externalapi.DomainCoinbaseData {
	opTrueScript, _ := testutils.OpTrueScript()
	return &externalapi.DomainCoinbaseData{
		ScriptPublicKey: opTrueScript,
		ExtraData:       []byte{tag},
	}
}

func hasAcceptedTx(entries []*appmessage.AcceptedTransactionIDs, blockHash, txID string) bool {
	for _, entry := range entries {
		if entry.AcceptingBlockHash == blockHash {
			for _, id := range entry.AcceptedTransactionIDs {
				if id == txID {
					return true
				}
			}
		}
	}
	return false
}

// TestVirtualSelectedParentChainContinuation verifies page-by-page continuation
// against a real consensus DAG with merged parallel blocks and accepted transactions,
// both using the request MaxAddedChainBlocks field and using only the node cap.
func TestVirtualSelectedParentChainContinuation(t *testing.T) {
	testutils.ForAllNets(t, true, func(t *testing.T, consensusConfig *consensus.Config) {
		consensusConfig.BlockCoinbaseMaturity = 0
		factory := consensus.NewFactory()
		tc, teardown, err := factory.NewTestConsensus(consensusConfig, "TestVirtualSelectedParentChainContinuation")
		if err != nil {
			t.Fatalf("NewTestConsensus: %+v", err)
		}
		defer teardown(false)

		const chainLength = 12
		chain := make([]*externalapi.DomainHash, 0, chainLength)
		tip := consensusConfig.GenesisHash
		var spendTxID string

		for i := 0; i < chainLength; i++ {
			parents := []*externalapi.DomainHash{tip}
			var txs []*externalapi.DomainTransaction

			// Add a parallel sibling block before heights 3 and 7 and merge it into the chain block
			// so acceptance data carries multiple accepted transactions in one block.
			if i == 3 || i == 7 {
				sibling, _, err := tc.AddBlock([]*externalapi.DomainHash{chain[i-2]}, testCoinbaseData(byte(100+i)), nil)
				if err != nil {
					t.Fatalf("AddBlock sibling at %d: %+v", i, err)
				}
				parents = append(parents, sibling)
			}

			// Include a real non-coinbase spend transaction in block 4 (spending block 1's coinbase,
			// which was accepted by block 2).
			if i == 4 {
				block1, found, err := tc.GetBlock(chain[1])
				if err != nil || !found {
					t.Fatalf("GetBlock(chain[1]): found=%t err=%+v", found, err)
				}
				spendTx, err := testutils.CreateTransaction(block1.Transactions[0], 1)
				if err != nil {
					t.Fatalf("CreateTransaction: %+v", err)
				}
				spendTxID = consensushashing.TransactionID(spendTx).String()
				txs = []*externalapi.DomainTransaction{spendTx}
			}

			tip, _, err = tc.AddBlock(parents, testCoinbaseData(byte(i+1)), txs)
			if err != nil {
				t.Fatalf("AddBlock chain %d: %+v", i, err)
			}
			chain = append(chain, tip)
		}

		// Reference: single unlimited call from genesis.
		unlimitedCtx := newVSPCContext(consensusConfig, tc, 0)
		baseline := callVSPC(t, unlimitedCtx, consensusConfig.GenesisHash.String(), true, 0)
		if baseline.Error != nil {
			t.Fatalf("baseline call error: %s", baseline.Error.Message)
		}
		if len(baseline.RemovedChainBlockHashes) != 0 {
			t.Fatalf("baseline removed = %v, want empty", baseline.RemovedChainBlockHashes)
		}
		if len(baseline.AddedChainBlockHashes) != chainLength {
			t.Fatalf("baseline added = %d, want %d", len(baseline.AddedChainBlockHashes), chainLength)
		}
		if len(baseline.AcceptedTransactionIDs) != chainLength {
			t.Fatalf("baseline accepted tx entries = %d, want %d", len(baseline.AcceptedTransactionIDs), chainLength)
		}

		foundSpendTx := false
		foundMultiTxBlock := false
		for _, entry := range baseline.AcceptedTransactionIDs {
			if len(entry.AcceptedTransactionIDs) >= 2 {
				foundMultiTxBlock = true
			}
			for _, txID := range entry.AcceptedTransactionIDs {
				if txID == spendTxID {
					foundSpendTx = true
				}
			}
		}
		if !foundMultiTxBlock {
			t.Fatalf("expected at least one chain block to accept >= 2 transactions in baseline")
		}
		if !foundSpendTx {
			t.Fatalf("expected spend transaction %s to appear in baseline AcceptedTransactionIDs", spendTxID)
		}

		modes := []struct {
			name         string
			requested    uint64
			nodeCap      uint64
			effectiveCap int
		}{
			{name: "field_1", requested: 1, nodeCap: 0, effectiveCap: 1},
			{name: "field_3_exact_divisor", requested: 3, nodeCap: 0, effectiveCap: 3},
			{name: "field_5_non_divisor", requested: 5, nodeCap: 0, effectiveCap: 5},
			{name: "field_12_exact_length", requested: chainLength, nodeCap: 0, effectiveCap: chainLength},
			{name: "field_17_above_length", requested: chainLength + 5, nodeCap: 0, effectiveCap: chainLength + 5},
			{name: "node_cap_1", requested: 0, nodeCap: 1, effectiveCap: 1},
			{name: "node_cap_3_exact_divisor", requested: 0, nodeCap: 3, effectiveCap: 3},
			{name: "node_cap_5_non_divisor", requested: 0, nodeCap: 5, effectiveCap: 5},
			{name: "node_cap_12_exact_length", requested: 0, nodeCap: chainLength, effectiveCap: chainLength},
			{name: "node_cap_17_above_length", requested: 0, nodeCap: chainLength + 5, effectiveCap: chainLength + 5},
			{name: "both_field_lower", requested: 3, nodeCap: 5, effectiveCap: 3},
			{name: "both_node_cap_lower", requested: 5, nodeCap: 3, effectiveCap: 3},
		}

		for _, mode := range modes {
			t.Run(mode.name, func(t *testing.T) {
				ctx := newVSPCContext(consensusConfig, tc, mode.nodeCap)
				startHash := consensusConfig.GenesisHash.String()
				seen := make(map[string]struct{}, chainLength)
				var joinedAdded []string
				var joinedAccepted []*appmessage.AcceptedTransactionIDs
				pages := 0

				for {
					pages++
					if pages > chainLength+5 {
						t.Fatalf("pagination did not terminate after %d calls", pages)
					}
					resp := callVSPC(t, ctx, startHash, true, mode.requested)
					if resp.Error != nil {
						t.Fatalf("page %d from %s: unexpected error: %s", pages, startHash, resp.Error.Message)
					}
					if len(resp.RemovedChainBlockHashes) != 0 {
						t.Fatalf("page %d: unexpected removed hashes: %v", pages, resp.RemovedChainBlockHashes)
					}
					if len(resp.AddedChainBlockHashes) > mode.effectiveCap {
						t.Fatalf("page %d: got %d added blocks, want at most %d", pages, len(resp.AddedChainBlockHashes), mode.effectiveCap)
					}
					if len(resp.AcceptedTransactionIDs) != len(resp.AddedChainBlockHashes) {
						t.Fatalf("page %d: accepted tx entries %d != added blocks %d",
							pages, len(resp.AcceptedTransactionIDs), len(resp.AddedChainBlockHashes))
					}
					wantTruncated := len(seen)+len(resp.AddedChainBlockHashes) < chainLength
					if resp.Truncated != wantTruncated {
						t.Fatalf("page %d with %d added after %d read: truncated = %t, want %t",
							pages, len(resp.AddedChainBlockHashes), len(seen), resp.Truncated, wantTruncated)
					}
					for i, hash := range resp.AddedChainBlockHashes {
						if _, dup := seen[hash]; dup {
							t.Fatalf("page %d: duplicate hash %s", pages, hash)
						}
						seen[hash] = struct{}{}
						if resp.AcceptedTransactionIDs[i].AcceptingBlockHash != hash {
							t.Fatalf("page %d index %d: AcceptingBlockHash %s != Added %s",
								pages, i, resp.AcceptedTransactionIDs[i].AcceptingBlockHash, hash)
						}
					}
					joinedAdded = append(joinedAdded, resp.AddedChainBlockHashes...)
					joinedAccepted = append(joinedAccepted, resp.AcceptedTransactionIDs...)
					if !resp.Truncated {
						break
					}
					startHash = resp.AddedChainBlockHashes[len(resp.AddedChainBlockHashes)-1]
				}

				if !reflect.DeepEqual(joinedAdded, baseline.AddedChainBlockHashes) {
					t.Fatalf("joined added hashes mismatch:\ngot:  %v\nwant: %v", joinedAdded, baseline.AddedChainBlockHashes)
				}
				if !reflect.DeepEqual(joinedAccepted, baseline.AcceptedTransactionIDs) {
					t.Fatalf("joined accepted transaction IDs mismatch:\ngot:  %+v\nwant: %+v", joinedAccepted, baseline.AcceptedTransactionIDs)
				}

				// A client that stops when truncated is false makes no trailing empty call, also when
				// the chain length is a multiple of the page size.
				if wantPages := (chainLength + mode.effectiveCap - 1) / mode.effectiveCap; pages != wantPages {
					t.Fatalf("read the chain in %d calls, want %d", pages, wantPages)
				}
			})
		}
	})
}

// clientChainState models a paginated RPC client maintaining the local selected-parent
// chain and per-block accepted transaction IDs across pages and reorgs.
type clientChainState struct {
	hashes   []string
	accepted []*appmessage.AcceptedTransactionIDs
}

func (c *clientChainState) applyPage(t *testing.T, resp *appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage) {
	t.Helper()
	if len(resp.AcceptedTransactionIDs) != len(resp.AddedChainBlockHashes) {
		t.Fatalf("accepted tx entries %d != added blocks %d",
			len(resp.AcceptedTransactionIDs), len(resp.AddedChainBlockHashes))
	}
	// Removed hashes are returned high-to-low, matching popping from the tail of our local chain.
	for _, removed := range resp.RemovedChainBlockHashes {
		if len(c.hashes) == 0 {
			t.Fatalf("removed %s but local chain is empty", removed)
		}
		tail := c.hashes[len(c.hashes)-1]
		if tail != removed {
			t.Fatalf("removed %s does not match local chain tail %s", removed, tail)
		}
		c.hashes = c.hashes[:len(c.hashes)-1]
		c.accepted = c.accepted[:len(c.accepted)-1]
	}
	c.hashes = append(c.hashes, resp.AddedChainBlockHashes...)
	c.accepted = append(c.accepted, resp.AcceptedTransactionIDs...)
}

// TestVirtualSelectedParentChainContinuationWithReorg verifies what happens when a reorg
// occurs between two paginated calls:
//   - within the node's maxRemoved cap (both request-field and node-cap-only modes),
//     the next page returns removed hashes high-to-low alongside the first page of the
//     new branch, and the client rebuilds the exact post-reorg chain and accepted txs;
//   - when the reorg removes more blocks than RPCMaxChainBlocks, continuing from the
//     orphaned cursor is refused and the client must rewind to an earlier on-chain hash.
func TestVirtualSelectedParentChainContinuationWithReorg(t *testing.T) {
	testutils.ForAllNets(t, true, func(t *testing.T, consensusConfig *consensus.Config) {
		setupInitialChain := func(t *testing.T, name string) (testapi.TestConsensus, func(bool), []*externalapi.DomainHash, string) {
			t.Helper()
			consensusConfig.BlockCoinbaseMaturity = 0
			factory := consensus.NewFactory()
			tc, teardown, err := factory.NewTestConsensus(consensusConfig, name)
			if err != nil {
				t.Fatalf("NewTestConsensus: %+v", err)
			}
			// Initial chain A1..A7 over genesis (indices 0..6).
			// A2 (index 1) has a spendable coinbase paying for A1 and is the fork point.
			// A4 (index 3) carries a real non-coinbase transaction spending A2's coinbase,
			// which is accepted by A5 on branch A and re-accepted by B4 when B4 merges A4.
			chainA := make([]*externalapi.DomainHash, 0, 7)
			tip := consensusConfig.GenesisHash
			var a4SpendTxID string
			for i := 0; i < 7; i++ {
				var txs []*externalapi.DomainTransaction
				if i == 3 {
					blockA2, found, err := tc.GetBlock(chainA[1])
					if err != nil || !found {
						t.Fatalf("GetBlock(A2): found=%t err=%+v", found, err)
					}
					spendTx, err := testutils.CreateTransaction(blockA2.Transactions[0], 1)
					if err != nil {
						t.Fatalf("CreateTransaction: %+v", err)
					}
					a4SpendTxID = consensushashing.TransactionID(spendTx).String()
					txs = []*externalapi.DomainTransaction{spendTx}
				}
				tip, _, err = tc.AddBlock([]*externalapi.DomainHash{tip}, testCoinbaseData(byte(i+1)), txs)
				if err != nil {
					t.Fatalf("AddBlock A%d: %+v", i+1, err)
				}
				chainA = append(chainA, tip)
			}
			return tc, teardown, chainA, a4SpendTxID
		}

		triggerReorgFromA2 := func(t *testing.T, tc testapi.TestConsensus, chainA []*externalapi.DomainHash) []*externalapi.DomainHash {
			t.Helper()
			// Fork from A2 (chainA[1]) with 7 blocks B1..B7 (heavier than A3..A7's 5 blocks).
			// B4 merges A4 (chainA[3]) so A4's spend tx moves from being accepted by A5
			// on the old chain to being accepted by B4 on the new chain.
			chainB := make([]*externalapi.DomainHash, 0, 7)
			tip := chainA[1]
			for i := 0; i < 7; i++ {
				parents := []*externalapi.DomainHash{tip}
				if i == 3 {
					parents = append(parents, chainA[3])
				}
				var err error
				tip, _, err = tc.AddBlock(parents, testCoinbaseData(byte(50+i)), nil)
				if err != nil {
					t.Fatalf("AddBlock B%d: %+v", i+1, err)
				}
				chainB = append(chainB, tip)
			}
			vsp, err := tc.GetVirtualSelectedParent()
			if err != nil {
				t.Fatalf("GetVirtualSelectedParent: %+v", err)
			}
			if !vsp.Equal(chainB[len(chainB)-1]) {
				t.Fatalf("reorg did not switch virtual selected parent to B7: got %s, want %s", vsp, chainB[len(chainB)-1])
			}
			return chainB
		}

		// Case 1: Reorg across page boundaries when using MaxAddedChainBlocks
		// (both with nodeCap=0 and with nodeCap=10 > removedCount=4 > requested=2).
		for _, nodeCap := range []uint64{0, 10} {
			name := "request_field_reorg_node_cap_0"
			if nodeCap != 0 {
				name = "request_field_reorg_node_cap_10"
			}
			t.Run(name, func(t *testing.T) {
				tc, teardown, chainA, a4SpendTxID := setupInitialChain(t, "TestVSPCReorg_"+name)
				defer teardown(false)

				ctx := newVSPCContext(consensusConfig, tc, nodeCap)
				var client clientChainState
				startHash := consensusConfig.GenesisHash.String()

				// Read 3 pages of 2 blocks each -> [A1, A2], [A3, A4], [A5, A6]; cursor = A6.
				for page := 1; page <= 3; page++ {
					resp := callVSPC(t, ctx, startHash, true, 2)
					if resp.Error != nil {
						t.Fatalf("pre-reorg page %d error: %s", page, resp.Error.Message)
					}
					if len(resp.RemovedChainBlockHashes) != 0 || len(resp.AddedChainBlockHashes) != 2 || !resp.Truncated {
						t.Fatalf("pre-reorg page %d: got removed=%d added=%d truncated=%t, want 0, 2 and true",
							page, len(resp.RemovedChainBlockHashes), len(resp.AddedChainBlockHashes), resp.Truncated)
					}
					client.applyPage(t, resp)
					startHash = resp.AddedChainBlockHashes[len(resp.AddedChainBlockHashes)-1]
				}
				if startHash != chainA[5].String() {
					t.Fatalf("cursor before reorg = %s, want A6 (%s)", startHash, chainA[5])
				}
				if !hasAcceptedTx(client.accepted, chainA[4].String(), a4SpendTxID) {
					t.Fatalf("expected A4 spend tx %s to be accepted by A5 (%s) before reorg", a4SpendTxID, chainA[4])
				}

				// Reorg happens between page 3 and page 4: fork at A2, removing A6, A5, A4, A3 (4 blocks).
				chainB := triggerReorgFromA2(t, tc, chainA)

				// Page 4 from orphaned cursor A6:
				// Removed must be [A6, A5, A4, A3] (high-to-low, spanning pages 3 and 2, exceeding requested=2).
				// Added must be [B1, B2] (bounded by requested=2).
				reorgPage := callVSPC(t, ctx, startHash, true, 2)
				if reorgPage.Error != nil {
					t.Fatalf("reorg page error: %s", reorgPage.Error.Message)
				}
				wantRemoved := []string{chainA[5].String(), chainA[4].String(), chainA[3].String(), chainA[2].String()}
				if !reflect.DeepEqual(reorgPage.RemovedChainBlockHashes, wantRemoved) {
					t.Fatalf("reorg page removed:\ngot:  %v\nwant: %v", reorgPage.RemovedChainBlockHashes, wantRemoved)
				}
				wantAdded := []string{chainB[0].String(), chainB[1].String()}
				if !reflect.DeepEqual(reorgPage.AddedChainBlockHashes, wantAdded) {
					t.Fatalf("reorg page added:\ngot:  %v\nwant: %v", reorgPage.AddedChainBlockHashes, wantAdded)
				}
				if !reorgPage.Truncated {
					t.Fatalf("reorg page: truncated = false with B3..B7 still to read")
				}
				client.applyPage(t, reorgPage)
				startHash = reorgPage.AddedChainBlockHashes[len(reorgPage.AddedChainBlockHashes)-1]

				// Finish reading the remaining pages of B3..B7.
				for step := 0; ; step++ {
					if step == 10 {
						t.Fatalf("post-reorg reading did not end with truncated = false")
					}
					resp := callVSPC(t, ctx, startHash, true, 2)
					if resp.Error != nil {
						t.Fatalf("post-reorg page %d error: %s", step, resp.Error.Message)
					}
					if len(resp.RemovedChainBlockHashes) != 0 {
						t.Fatalf("post-reorg page %d unexpected removed: %v", step, resp.RemovedChainBlockHashes)
					}
					if len(resp.AddedChainBlockHashes) == 0 || len(resp.AddedChainBlockHashes) > 2 {
						t.Fatalf("post-reorg page %d added %d, want 1 or 2", step, len(resp.AddedChainBlockHashes))
					}
					client.applyPage(t, resp)
					if !resp.Truncated {
						break
					}
					startHash = resp.AddedChainBlockHashes[len(resp.AddedChainBlockHashes)-1]
				}

				// Compare client's rebuilt state with one unlimited post-reorg call from genesis.
				unlimited := callVSPC(t, newVSPCContext(consensusConfig, tc, 0), consensusConfig.GenesisHash.String(), true, 0)
				if unlimited.Error != nil {
					t.Fatalf("post-reorg unlimited error: %s", unlimited.Error.Message)
				}
				if !reflect.DeepEqual(client.hashes, unlimited.AddedChainBlockHashes) {
					t.Fatalf("rebuilt chain mismatch:\ngot:  %v\nwant: %v", client.hashes, unlimited.AddedChainBlockHashes)
				}
				if !reflect.DeepEqual(client.accepted, unlimited.AcceptedTransactionIDs) {
					t.Fatalf("rebuilt accepted tx IDs mismatch:\ngot:  %+v\nwant: %+v", client.accepted, unlimited.AcceptedTransactionIDs)
				}

				// Verify A4's spend tx moved from orphaned A5 to accepting block B4 (chainB[3]).
				for _, entry := range client.accepted {
					if entry.AcceptingBlockHash == chainA[4].String() {
						t.Fatalf("orphaned block A5 still present in rebuilt accepted tx list")
					}
				}
				if !hasAcceptedTx(client.accepted, chainB[3].String(), a4SpendTxID) {
					t.Fatalf("expected A4 spend tx %s to be accepted by B4 (%s) after reorg", a4SpendTxID, chainB[3])
				}
			})
		}

		// Case 2: Reorg when using only the node cap (requested=0, nodeCap=4), within cap.
		t.Run("node_cap_only_reorg_within_cap", func(t *testing.T) {
			tc, teardown, chainA, a4SpendTxID := setupInitialChain(t, "TestVSPCReorg_node_cap_ok")
			defer teardown(false)

			ctx := newVSPCContext(consensusConfig, tc, 4)
			var client clientChainState
			startHash := consensusConfig.GenesisHash.String()

			// Read page 1 -> [A1, A2, A3, A4], cursor = A4.
			page1 := callVSPC(t, ctx, startHash, true, 0)
			if page1.Error != nil {
				t.Fatalf("page 1 error: %s", page1.Error.Message)
			}
			if len(page1.AddedChainBlockHashes) != 4 || !page1.Truncated {
				t.Fatalf("page 1 added %d, truncated = %t, want 4 and true", len(page1.AddedChainBlockHashes), page1.Truncated)
			}
			client.applyPage(t, page1)
			startHash = page1.AddedChainBlockHashes[len(page1.AddedChainBlockHashes)-1]

			// Reorg from A2 -> removes [A4, A3] (2 blocks <= nodeCap 4).
			chainB := triggerReorgFromA2(t, tc, chainA)

			page2 := callVSPC(t, ctx, startHash, true, 0)
			if page2.Error != nil {
				t.Fatalf("page 2 after reorg error: %s", page2.Error.Message)
			}
			wantRemoved := []string{chainA[3].String(), chainA[2].String()}
			if !reflect.DeepEqual(page2.RemovedChainBlockHashes, wantRemoved) {
				t.Fatalf("page 2 removed:\ngot:  %v\nwant: %v", page2.RemovedChainBlockHashes, wantRemoved)
			}
			wantAdded := []string{chainB[0].String(), chainB[1].String(), chainB[2].String(), chainB[3].String()}
			if !reflect.DeepEqual(page2.AddedChainBlockHashes, wantAdded) {
				t.Fatalf("page 2 added:\ngot:  %v\nwant: %v", page2.AddedChainBlockHashes, wantAdded)
			}
			if !page2.Truncated {
				t.Fatalf("page 2: truncated = false with B5..B7 still to read")
			}
			client.applyPage(t, page2)
			startHash = page2.AddedChainBlockHashes[len(page2.AddedChainBlockHashes)-1]

			for step := 0; ; step++ {
				if step == 10 {
					t.Fatalf("post-reorg reading did not end with truncated = false")
				}
				resp := callVSPC(t, ctx, startHash, true, 0)
				if resp.Error != nil {
					t.Fatalf("post-reorg page %d error: %s", step, resp.Error.Message)
				}
				if len(resp.RemovedChainBlockHashes) != 0 {
					t.Fatalf("post-reorg page %d unexpected removed: %v", step, resp.RemovedChainBlockHashes)
				}
				if len(resp.AddedChainBlockHashes) == 0 || len(resp.AddedChainBlockHashes) > 4 {
					t.Fatalf("post-reorg page %d added %d, want 1 to 4", step, len(resp.AddedChainBlockHashes))
				}
				client.applyPage(t, resp)
				if !resp.Truncated {
					break
				}
				startHash = resp.AddedChainBlockHashes[len(resp.AddedChainBlockHashes)-1]
			}

			unlimited := callVSPC(t, newVSPCContext(consensusConfig, tc, 0), consensusConfig.GenesisHash.String(), true, 0)
			if unlimited.Error != nil {
				t.Fatalf("post-reorg unlimited error: %s", unlimited.Error.Message)
			}
			if !reflect.DeepEqual(client.hashes, unlimited.AddedChainBlockHashes) {
				t.Fatalf("rebuilt chain mismatch:\ngot:  %v\nwant: %v", client.hashes, unlimited.AddedChainBlockHashes)
			}
			if !reflect.DeepEqual(client.accepted, unlimited.AcceptedTransactionIDs) {
				t.Fatalf("rebuilt accepted tx IDs mismatch:\ngot:  %+v\nwant: %+v", client.accepted, unlimited.AcceptedTransactionIDs)
			}
			if !hasAcceptedTx(client.accepted, chainB[3].String(), a4SpendTxID) {
				t.Fatalf("expected A4 spend tx %s to be accepted by B4 (%s) after reorg", a4SpendTxID, chainB[3])
			}
		})

		// Case 3: Reorg deeper than RPCMaxChainBlocks refuses continuation from the orphaned
		// cursor; the client must rewind to an earlier saved on-chain hash to recover.
		t.Run("reorg_deeper_than_node_cap_refused_then_rewound", func(t *testing.T) {
			tc, teardown, chainA, _ := setupInitialChain(t, "TestVSPCReorg_deep_refused")
			defer teardown(false)

			ctx := newVSPCContext(consensusConfig, tc, 3)
			var client clientChainState
			startHash := consensusConfig.GenesisHash.String()

			// Read 2 pages of 3 -> [A1, A2, A3], [A4, A5, A6]; cursor = A6.
			for page := 1; page <= 2; page++ {
				resp := callVSPC(t, ctx, startHash, true, 0)
				if resp.Error != nil {
					t.Fatalf("pre-reorg page %d error: %s", page, resp.Error.Message)
				}
				if len(resp.AddedChainBlockHashes) != 3 || !resp.Truncated {
					t.Fatalf("pre-reorg page %d: added %d, truncated = %t, want 3 and true",
						page, len(resp.AddedChainBlockHashes), resp.Truncated)
				}
				client.applyPage(t, resp)
				startHash = resp.AddedChainBlockHashes[len(resp.AddedChainBlockHashes)-1]
			}

			// Reorg from A2: A6 is now 4 blocks off the chain ([A6, A5, A4, A3]), exceeding nodeCap=3.
			_ = triggerReorgFromA2(t, tc, chainA)

			refused := callVSPC(t, ctx, startHash, true, 0)
			if refused.Error == nil {
				t.Fatalf("expected refusal for cursor 4 blocks off chain with nodeCap=3, got removed=%v added=%v",
					refused.RemovedChainBlockHashes, refused.AddedChainBlockHashes)
			}
			if !strings.Contains(refused.Error.Message, "more than 3 blocks off the selected parent chain") {
				t.Fatalf("unexpected refusal error: %s", refused.Error.Message)
			}
			if refused.Truncated || len(refused.AddedChainBlockHashes) != 0 || len(refused.RemovedChainBlockHashes) != 0 {
				t.Fatalf("refusal carries truncated = %t, %d added, %d removed",
					refused.Truncated, len(refused.AddedChainBlockHashes), len(refused.RemovedChainBlockHashes))
			}

			// Rewind client state back to A2 (index 1) and resume paging.
			client.hashes = client.hashes[:2]
			client.accepted = client.accepted[:2]
			startHash = client.hashes[1]

			for step := 0; ; step++ {
				if step == 10 {
					t.Fatalf("recovery did not end with truncated = false")
				}
				resp := callVSPC(t, ctx, startHash, true, 0)
				if resp.Error != nil {
					t.Fatalf("recovery page %d error: %s", step, resp.Error.Message)
				}
				if len(resp.RemovedChainBlockHashes) != 0 {
					t.Fatalf("recovery page %d unexpected removed: %v", step, resp.RemovedChainBlockHashes)
				}
				client.applyPage(t, resp)
				if !resp.Truncated {
					break
				}
				startHash = resp.AddedChainBlockHashes[len(resp.AddedChainBlockHashes)-1]
			}

			unlimited := callVSPC(t, newVSPCContext(consensusConfig, tc, 0), consensusConfig.GenesisHash.String(), true, 0)
			if unlimited.Error != nil {
				t.Fatalf("post-reorg unlimited error: %s", unlimited.Error.Message)
			}
			if !reflect.DeepEqual(client.hashes, unlimited.AddedChainBlockHashes) {
				t.Fatalf("recovered chain mismatch:\ngot:  %v\nwant: %v", client.hashes, unlimited.AddedChainBlockHashes)
			}
			if !reflect.DeepEqual(client.accepted, unlimited.AcceptedTransactionIDs) {
				t.Fatalf("recovered accepted tx IDs mismatch:\ngot:  %+v\nwant: %+v", client.accepted, unlimited.AcceptedTransactionIDs)
			}
		})
	})
}
