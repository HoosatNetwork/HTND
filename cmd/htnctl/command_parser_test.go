package main

import (
	"strings"
	"testing"
)

// TestGetVirtualSelectedParentChainFromBlockTakesTwoOrThreeArguments pins that the command still
// takes the two arguments it took before maxAddedChainBlocks was added, with 0 (the node's maximum)
// for the third, that a third argument is read, and that other commands still need all of theirs.
func TestGetVirtualSelectedParentChainFromBlockTakesTwoOrThreeArguments(t *testing.T) {
	const startHash = "0000000000000000000000000000000000000000000000000000000000000001"
	commands := commandDescriptions()

	twoArguments, err := parseCommand([]string{"GetVirtualSelectedParentChainFromBlock", startHash, "true"}, commands)
	if err != nil {
		t.Fatalf("two arguments: %+v", err)
	}
	request := twoArguments.GetGetVirtualSelectedParentChainFromBlockRequest()
	if request.StartHash != startHash || !request.IncludeAcceptedTransactionIds || request.MaxAddedChainBlocks != 0 {
		t.Fatalf("two arguments: got %+v", request)
	}

	threeArguments, err := parseCommand([]string{"GetVirtualSelectedParentChainFromBlock", startHash, "false", "500"}, commands)
	if err != nil {
		t.Fatalf("three arguments: %+v", err)
	}
	if request := threeArguments.GetGetVirtualSelectedParentChainFromBlockRequest(); request.MaxAddedChainBlocks != 500 {
		t.Fatalf("three arguments: got %+v", request)
	}

	if _, err := parseCommand([]string{"GetVirtualSelectedParentChainFromBlock", startHash}, commands); err == nil ||
		!strings.Contains(err.Error(), "expects 3 parameters but got 1") {
		t.Fatalf("one argument: got %v, want the parameter count error", err)
	}
	if _, err := parseCommand([]string{"GetBlock", startHash}, commands); err == nil {
		t.Fatalf("GetBlock with one of its two arguments was accepted")
	}
}
