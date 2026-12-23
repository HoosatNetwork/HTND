package main

import (
	"fmt"
	"strings"
	"testing"
)

// TestGetVirtualSelectedParentChainFromBlockTakesTwoOrThreeArguments pins that the command still
// takes the two arguments it took before maxAddedChainBlocks was added, with 0 (the node's maximum)
// for the third, that a third argument is read ("-" as 0), that any other count is refused with the
// counts it takes, and that other commands still need all of theirs.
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

	dashArgument, err := parseCommand([]string{"GetVirtualSelectedParentChainFromBlock", startHash, "false", "-"}, commands)
	if err != nil {
		t.Fatalf("\"-\" as third argument: %+v", err)
	}
	if request := dashArgument.GetGetVirtualSelectedParentChainFromBlockRequest(); request.MaxAddedChainBlocks != 0 {
		t.Fatalf("\"-\" as third argument: got %+v", request)
	}

	for _, arguments := range [][]string{{}, {startHash}, {startHash, "false", "500", "1"}} {
		_, err := parseCommand(append([]string{"GetVirtualSelectedParentChainFromBlock"}, arguments...), commands)
		if want := fmt.Sprintf("expects 2 to 3 parameters but got %d", len(arguments)); err == nil ||
			!strings.Contains(err.Error(), want) {
			t.Fatalf("%d arguments: got %v, want %q", len(arguments), err, want)
		}
	}
	if _, err := parseCommand([]string{"GetBlock", startHash}, commands); err == nil ||
		!strings.Contains(err.Error(), "expects 2 parameters but got 1") {
		t.Fatalf("GetBlock with one of its two arguments: got %v, want the parameter count error", err)
	}
}
