package rpchandlers

import (
	"strings"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/consensushashing"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
	"github.com/HoosatNetwork/HTND/v2/domain/miningmanager"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
	"github.com/pkg/errors"
)

// carrierConsensus is unreadableConsensus whose block scan returns a block that carries the transaction and
// whose selected parent chain meets the virtual's at chain block carrierParent.
type carrierConsensus struct {
	*unreadableConsensus
	carrierParent int
	carrierStatus externalapi.BlockStatus
	tipErr        error
	infoUnreadAt  int  // index of the chain block whose info cannot be read, 0 for none
	noGenesis     bool // the chain ends in a block this node does not have
	noCarrier     bool // the block scan finds no block with the transaction
}

func (c *carrierConsensus) GetVirtualSelectedParent() (*externalapi.DomainHash, error) {
	return c.chain[len(c.chain)-1], c.tipErr
}

func (c *carrierConsensus) GetBlockByTransactionID(*externalapi.DomainTransactionID) (*externalapi.DomainBlock, error) {
	if c.noCarrier {
		return nil, consensus.ErrTransactionNotInAnyBlock
	}
	return dagconfig.DevnetParams.GenesisBlock, nil // any block that is not on the chain
}

func (c *carrierConsensus) GetBlockInfo(blockHash *externalapi.DomainHash) (*externalapi.BlockInfo, error) {
	for i, hash := range c.chain {
		if hash.Equal(blockHash) {
			if i > 0 && i == c.infoUnreadAt {
				return nil, errors.New("unreadable")
			}
			if i == 0 && c.noGenesis {
				return &externalapi.BlockInfo{}, nil
			}
			info := &externalapi.BlockInfo{Exists: true, BlockStatus: externalapi.StatusUTXOValid, BlueScore: uint64(i)}
			if i > 0 {
				info.SelectedParent = c.chain[i-1]
			}
			return info, nil
		}
	}
	return &externalapi.BlockInfo{Exists: true, BlockStatus: c.carrierStatus}, nil
}

func (c *carrierConsensus) GetVirtualSelectedParentChainFromBlockWithLimit(_ *externalapi.DomainHash,
	maxAdded, maxRemoved uint64,
) (*externalapi.SelectedChainPath, error) {
	return c.unreadableConsensus.GetVirtualSelectedParentChainFromBlockWithLimit(c.chain[c.carrierParent], maxAdded, maxRemoved)
}

type carrierDomain struct {
	longChainDomain
	consensus *carrierConsensus
}

func (d carrierDomain) Consensus() externalapi.Consensus           { return d.consensus }
func (d carrierDomain) MiningManager() miningmanager.MiningManager { return emptyMempool{} }

// TestTransactionStatusWithAnUnreadableRecentChain pins the answer when the search of the recent chain blocks
// could not read one of them and the block scan returns a block that sits above it: the chain block which
// accepted the transaction may be the unread one, so the answer is unknown, not pending or invalid.
func TestTransactionStatusWithAnUnreadableRecentChain(t *testing.T) {
	transaction := &externalapi.DomainTransaction{Payload: []byte("recent")}
	unreadable := errors.New("unreadable")

	tests := []struct {
		name               string
		unreadAt, mergedAt int // indexes of chain blocks, -1 for none
		acceptedThen       bool
		infoUnreadAt       int
		noGenesis          bool
		carrierInvalid     bool
		noCarrier          bool
		tipErr             error
		safeRPC            bool
		wantStatus         appmessage.TransactionStatus
		wantError          string
	}{
		{name: "copy rejected above the unread block", unreadAt: 3, mergedAt: 7,
			wantStatus: appmessage.TransactionStatusUnknown, wantError: "could not be completed"},
		{name: "copy not merged", unreadAt: 3, mergedAt: -1,
			wantStatus: appmessage.TransactionStatusUnknown, wantError: "could not be completed"},
		{name: "accepted below the unread block", unreadAt: 8, mergedAt: 7, acceptedThen: true,
			wantStatus: appmessage.TransactionStatusAccepted},
		{name: "accepted below a block without info", unreadAt: -1, infoUnreadAt: 8, mergedAt: 7, acceptedThen: true,
			wantStatus: appmessage.TransactionStatusAccepted},
		{name: "chain ends in a missing block", unreadAt: -1, noGenesis: true, mergedAt: -1,
			wantStatus: appmessage.TransactionStatusUnknown, wantError: "could not be completed"},
		{name: "invalid copy, unread block", unreadAt: 3, mergedAt: -1, carrierInvalid: true,
			wantStatus: appmessage.TransactionStatusUnknown, wantError: "could not be completed"},
		{name: "invalid copy, all read", unreadAt: -1, mergedAt: -1, carrierInvalid: true,
			wantStatus: appmessage.TransactionStatusInvalid},
		{name: "in no block, unread block", unreadAt: 3, mergedAt: -1, noCarrier: true,
			wantStatus: appmessage.TransactionStatusUnknown, wantError: "could not be completed"},
		{name: "in no block, all read", unreadAt: -1, mergedAt: -1, noCarrier: true,
			wantStatus: appmessage.TransactionStatusNotFound},
		{name: "genesis unread, copy not merged", unreadAt: 0, mergedAt: -1, wantStatus: appmessage.TransactionStatusPending},
		{name: "all read, copy rejected", unreadAt: -1, mergedAt: 7, wantStatus: appmessage.TransactionStatusInvalid},
		{name: "safe RPC, unread block", unreadAt: 3, mergedAt: -1, safeRPC: true,
			wantStatus: appmessage.TransactionStatusUnknown, wantError: "could not be completed"},
		{name: "safe RPC, tip unread", unreadAt: -1, mergedAt: -1, tipErr: unreadable, safeRPC: true,
			wantStatus: appmessage.TransactionStatusUnknown, wantError: "could not be completed"},
		{name: "safe RPC, all read", unreadAt: -1, mergedAt: -1, safeRPC: true,
			wantStatus: appmessage.TransactionStatusUnknown, wantError: "is not in the mempool or accepted"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fakeConsensus := &carrierConsensus{
				unreadableConsensus: &unreadableConsensus{
					verdictConsensus: &verdictConsensus{longChainConsensus: newLongChainConsensus(10),
						transaction: transaction, mergedAt: test.mergedAt, acceptedThen: test.acceptedThen},
					unreadAt: test.unreadAt,
				},
				carrierParent: 5,
				carrierStatus: externalapi.StatusUTXOPendingVerification,
				tipErr:        test.tipErr,
				infoUnreadAt:  test.infoUnreadAt,
				noGenesis:     test.noGenesis,
				noCarrier:     test.noCarrier,
			}
			if !test.noGenesis {
				fakeConsensus.chain[0] = config.DefaultConfig().NetParams().GenesisHash
			}
			if test.carrierInvalid {
				fakeConsensus.carrierStatus = externalapi.StatusInvalid
			}
			cfg := config.DefaultConfig()
			cfg.SafeRPC = test.safeRPC
			context := &rpccontext.Context{Config: cfg, Domain: carrierDomain{consensus: fakeConsensus}}

			response, err := HandleGetTransactionStatus(context, nil, &appmessage.GetTransactionStatusRequestMessage{
				TransactionID: consensushashing.TransactionID(transaction).String()})
			if err != nil {
				t.Fatalf("HandleGetTransactionStatus: %+v", err)
			}
			status := response.(*appmessage.GetTransactionStatusResponseMessage)
			gotError := ""
			if status.Error != nil {
				gotError = status.Error.Message
			}
			if status.Status != test.wantStatus || (gotError == "") != (test.wantError == "") || !strings.Contains(gotError, test.wantError) {
				t.Fatalf("got status %v, error %q; want status %v, error containing %q",
					status.Status, gotError, test.wantStatus, test.wantError)
			}
		})
	}
}

type realDomain struct {
	longChainDomain
	consensus externalapi.Consensus
}

func (d realDomain) Consensus() externalapi.Consensus { return d.consensus }

// TestRecentSearchReachesGenesis pins that a chain shorter than the window counts as read, although the genesis
// has no acceptance data.
func TestRecentSearchReachesGenesis(t *testing.T) {
	cfg := config.DefaultConfig()
	params := *cfg.NetParams()
	params.SkipProofOfWork = true
	testConsensus, teardown, err := consensus.NewFactory().NewTestConsensus(
		&consensus.Config{Params: params}, "TestRecentSearchReachesGenesis")
	if err != nil {
		t.Fatalf("NewTestConsensus: %+v", err)
	}
	defer teardown(false)

	tip := cfg.NetParams().GenesisHash
	for range 3 {
		tip, _, err = testConsensus.AddBlock([]*externalapi.DomainHash{tip}, nil, nil)
		if err != nil {
			t.Fatalf("AddBlock: %+v", err)
		}
	}

	context := &rpccontext.Context{Config: cfg, Domain: realDomain{consensus: testConsensus}}
	acceptance, unread := findRecentlyAcceptedTransaction(context, &externalapi.DomainTransactionID{})
	if acceptance != nil || unread {
		t.Fatalf("got acceptance %v, unread %t for a chain that was read to its genesis", acceptance, unread)
	}
}
