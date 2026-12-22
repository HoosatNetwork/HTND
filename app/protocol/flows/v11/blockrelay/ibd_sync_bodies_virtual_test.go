package blockrelay

import (
	"testing"
	"time"

	"github.com/HoosatNetwork/HTND/v2/domain"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/consensushashing"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/network/netadapter/router"
)

// The interface is embedded rather than implemented: only the methods syncMissingBlockBodies reaches
// are overridden, and anything else panics on the nil interface instead of passing silently.
type syncBodiesConsensus struct {
	externalapi.Consensus
	blocks      map[externalapi.DomainHash]*externalapi.DomainBlock
	hashes      []*externalapi.DomainHash
	syncedUntil int    // IsNearlySynced answers true while fewer bodies than this are inserted
	inserted    []bool // updateVirtual of each inserted body
	resolves    int
}

func (c *syncBodiesConsensus) GetMissingBlockBodyHashes(*externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	return c.hashes, nil
}

func (c *syncBodiesConsensus) GetBlockHeader(hash *externalapi.DomainHash) (externalapi.BlockHeader, error) {
	return c.blocks[*hash].Header, nil
}

func (c *syncBodiesConsensus) IsNearlySynced() (bool, error) {
	return len(c.inserted) < c.syncedUntil, nil
}

func (c *syncBodiesConsensus) ValidateAndInsertBlock(_ *externalapi.DomainBlock, updateVirtual bool, _ bool) error {
	c.inserted = append(c.inserted, updateVirtual)
	return nil
}

func (c *syncBodiesConsensus) ResolveVirtual(func(uint64, uint64)) error {
	c.resolves++
	return nil
}

type syncBodiesContext struct {
	IBDContext
	domain domain.Domain
	config *config.Config
}

func (c *syncBodiesContext) Domain() domain.Domain                     { return c.domain }
func (c *syncBodiesContext) Config() *config.Config                    { return c.config }
func (c *syncBodiesContext) OnNewBlock(*externalapi.DomainBlock) error { return nil }
func (c *syncBodiesContext) OnNewBlockTemplate() error                 { return nil }
func (c *syncBodiesContext) UpdatePruningPointIfRequired()             {}

// TestSyncMissingBlockBodiesResolvesVirtualAfterUnupdatedInserts pins that once any body is inserted
// without updating virtual, the final resolve runs. The near-sync check is read once before the loop
// and again for every body; when the first reading was true and a later one false, the remaining
// bodies went in without a virtual update and the final resolve, gated on the first reading only,
// was skipped. IBD then reported success with virtual left behind the synced blocks.
func TestSyncMissingBlockBodiesResolvesVirtualAfterUnupdatedInserts(t *testing.T) {
	tests := []struct {
		name        string
		syncedUntil int
		wantSkipped bool // whether some body must be inserted without a virtual update
	}{
		{"falls behind during the loop", 1, true},
		{"behind from the start", 0, true},
		{"nearly synced throughout", 100, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			blocks := []*externalapi.DomainBlock{
				dagconfig.MainnetParams.GenesisBlock,
				dagconfig.TestnetParams.GenesisBlock,
				dagconfig.SimnetParams.GenesisBlock,
			}
			consensus := &syncBodiesConsensus{
				blocks:      map[externalapi.DomainHash]*externalapi.DomainBlock{},
				syncedUntil: test.syncedUntil,
			}
			for _, block := range blocks {
				hash := consensushashing.BlockHash(block)
				consensus.blocks[*hash] = block
				consensus.hashes = append(consensus.hashes, hash)
			}
			flow := &handleIBDFlow{
				IBDContext: &syncBodiesContext{
					domain: &repairTestDomain{consensus: consensus},
					config: &config.Config{Flags: &config.Flags{IBDDequeueTimeout: 2 * time.Second}},
				},
				incomingRoute:     router.NewRoute("incoming"),
				outgoingRoute:     router.NewRoute("outgoing"),
				lastRateCheckTime: time.Now(),
			}
			for _, block := range blocks {
				enqueueIBDBlock(t, flow.incomingRoute, block)
			}

			if err := flow.syncMissingBlockBodies(consensus.hashes[len(consensus.hashes)-1]); err != nil {
				t.Fatalf("syncMissingBlockBodies: %+v", err)
			}
			if len(consensus.inserted) != len(blocks) {
				t.Fatalf("inserted %d bodies, want %d", len(consensus.inserted), len(blocks))
			}
			skipped := false
			for _, updated := range consensus.inserted {
				skipped = skipped || !updated
			}
			if skipped != test.wantSkipped {
				t.Fatalf("a body inserted without a virtual update: %t, want %t", skipped, test.wantSkipped)
			}
			// Virtual has to end up resolved: by the final resolve if any body skipped the update,
			// and by the inserts themselves otherwise, where a second resolve would only cost time.
			wantResolves := 0
			if skipped {
				wantResolves = 1
			}
			if consensus.resolves != wantResolves {
				t.Fatalf("ResolveVirtual ran %d times, want %d", consensus.resolves, wantResolves)
			}
		})
	}
}
