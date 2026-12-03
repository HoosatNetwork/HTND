package server

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/network/netadapter/router"
	netserver "github.com/HoosatNetwork/HTND/v2/infrastructure/network/netadapter/server"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/network/netadapter/server/grpcserver"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/network/netadapter/server/grpcserver/protowire"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/network/rpcclient"
	"github.com/HoosatNetwork/HTND/v2/version"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestShowAddressesWithOccupiedNodeSlots(t *testing.T) {
	const activation = 258_000_000
	admission, err := grpcserver.NewRPCServer(nil, 2)
	if err != nil {
		t.Fatalf("NewRPCServer: %v", err)
	}
	admission.SetOnConnectedHandler(func(connection netserver.Connection) error {
		routes := router.NewRouter("test node")
		incoming, err := routes.AddIncomingRoute("test node requests", []appmessage.MessageCommand{
			appmessage.CmdGetInfoRequestMessage, appmessage.CmdGetBlockDAGInfoRequestMessage,
		})
		if err != nil {
			return err
		}
		connection.SetOnDisconnectedHandler(routes.Close)
		connection.Start(routes)
		go func() {
			for {
				request, err := incoming.Dequeue()
				if err != nil {
					return
				}
				var response appmessage.Message
				switch request.(type) {
				case *appmessage.GetInfoRequestMessage:
					response = appmessage.NewGetInfoResponseMessage("", 0, version.Version(), false, true, true, 0, 0, "")
				case *appmessage.GetBlockDAGInfoRequestMessage:
					response = &appmessage.GetBlockDAGInfoResponseMessage{VirtualDAAScore: activation}
				}
				if err := routes.OutgoingRoute().Enqueue(response); err != nil {
					return
				}
			}
		}()
		return nil
	})

	address := serveAddressTestNode(t, admission.(protowire.RPCServer))
	s := newMLWallet(t, 1, 1).s
	setAddressListingState(t, s, 1)
	foregroundClient := connectAddressTestNode(t, address)
	s.rpcClient = foregroundClient
	backgroundClient := connectAddressTestNode(t, address)
	s.backgroundRPCClient = backgroundClient
	for _, client := range []*rpcclient.RPCClient{foregroundClient, backgroundClient} {
		if info, err := client.GetBlockDAGInfo(); err != nil || info.VirtualDAAScore != activation {
			t.Fatalf("existing wallet stream could not fetch DAG info: %v, %v", info, err)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	addresses, err := s.ShowAddresses(ctx, &pb.ShowAddressesRequest{AddressType: pb.AddressType_ADDRESS_TYPE_MLDSA44})
	if err != nil || len(addresses.GetAddress()) != 1 {
		t.Fatalf("explicit listing with both node slots occupied: %v, %v", addresses, err)
	}
}

// A canceled listing's worker can keep the DAG-info route for up to 30 s. GetBalance must wait for the
// route before it takes s.lock, or NewAddress, which needs the write lock, waits with it. A caller that
// cancels stops waiting.
func TestGetBalanceWaitsForDAGInfoOutsideWalletLock(t *testing.T) {
	for _, cancelRequest := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", cancelRequest), func(t *testing.T) {
			node := &usableAddressesNode{usable: map[string]bool{}}
			s := newRescanTestServer(t, node, 0, 0)
			s.rpcClient = usableAddressesNodeClient(t, node)
			address := rescanTestAddress(external, 1)
			node.pay(address)
			s.addressSet[address] = &walletAddress{index: 1, keyChain: external}
			s.nextSyncStartIndex = 1000
			s.firstSyncDone.Store(true)

			s.dagInfoRequests.init.Do(func() { s.dagInfoRequests.active = make(chan struct{}, 1) })
			s.dagInfoRequests.active <- struct{}{} // the canceled listing's worker
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := s.GetBalance(ctx, &pb.GetBalanceRequest{})
				done <- err
			}()
			waitUntilGoroutineIn(t, "(*server).getBlockDAGInfo")
			select {
			case err := <-done:
				t.Fatalf("GetBalance returned while the route was held: %v", err)
			default:
			}
			if !s.lock.TryLock() {
				t.Fatal("GetBalance held the wallet lock while it waited for the DAG-info route")
			}
			s.lock.Unlock()
			if cancelRequest {
				cancel()
				select {
				case err := <-done:
					if status.Code(err) != codes.Canceled {
						t.Fatalf("canceled GetBalance returned %v, want Canceled", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("GetBalance kept waiting for the route after its caller canceled")
				}
				<-s.dagInfoRequests.active
				return
			}
			<-s.dagInfoRequests.active // the worker finishes
			if err := <-done; err != nil {
				t.Fatalf("GetBalance: %v", err)
			}
		})
	}
}

// A canceled listing's worker can keep the DAG-info route. NewAddress for an ML-DSA-44 address must wait for
// the route before it takes the write lock, or every other request waits with it.
func TestNewMLDSA44AddressWaitsForDAGInfoOutsideWalletLock(t *testing.T) {
	s := newMLWallet(t, 1, 1).s
	setAddressListingState(t, s, 1)
	checkWaitsForDAGInfoOutsideWalletLock(t, s, func(ctx context.Context) error {
		_, err := s.NewAddress(ctx, &pb.NewAddressRequest{AddressType: pb.AddressType_ADDRESS_TYPE_MLDSA44})
		return err
	})
	if index := s.keysFile.LastUsedExternalIndex(); index != 1 {
		t.Fatalf("a canceled NewAddress moved the last used index to %d", index)
	}
}

// GetExternalSpendableUTXOs must not wait for the DAG-info route under the wallet read lock either: a writer
// waiting for the lock keeps every later reader out.
func TestExternalSpendableUTXOsWaitsForDAGInfoOutsideWalletLock(t *testing.T) {
	w := newMLWallet(t, 1, 1)
	address := w.address(t, &walletAddress{index: 1, keyChain: libhtnwallet.ExternalKeychain}).String()
	connectCoinNode(t, w.s, &coinNode{})
	checkWaitsForDAGInfoOutsideWalletLock(t, w.s, func(ctx context.Context) error {
		_, err := w.s.GetExternalSpendableUTXOs(ctx, &pb.GetExternalSpendableUTXOsRequest{Address: address})
		return err
	})
}

// checkWaitsForDAGInfoOutsideWalletLock holds the DAG-info route as a canceled listing's worker would, runs
// call, and checks that call waits for the route without s.lock and stops waiting when its caller cancels.
func checkWaitsForDAGInfoOutsideWalletLock(t *testing.T, s *server, call func(ctx context.Context) error) {
	t.Helper()
	s.dagInfoRequests.init.Do(func() { s.dagInfoRequests.active = make(chan struct{}, 1) })
	s.dagInfoRequests.active <- struct{}{}
	defer func() { <-s.dagInfoRequests.active }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- call(ctx) }()
	waitUntilGoroutineIn(t, "(*server).getBlockDAGInfo")
	if !s.lock.TryLock() {
		t.Fatal("the request held the wallet lock while it waited for the DAG-info route")
	}
	s.lock.Unlock()
	cancel()
	select {
	case err := <-done:
		if status.Code(err) != codes.Canceled {
			t.Fatalf("canceled request returned %v, want Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the request kept waiting for the route after its caller canceled")
	}
}

// waitUntilGoroutineIn waits until some goroutine's stack contains function.
func waitUntilGoroutineIn(t *testing.T, function string) {
	t.Helper()
	buffer := make([]byte, 1<<20)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if strings.Contains(string(buffer[:runtime.Stack(buffer, true)]), function) {
			return
		}
	}
	t.Fatalf("no goroutine reached %s", function)
}
