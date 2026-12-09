package utils

import (
	"errors"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMLDSA44ChangeKeyUnavailableOverRPC(t *testing.T) {
	keyErr := status.Error(codes.Unknown, MLDSA44ChangeKeyUnavailable+": generate more ML-DSA-44 keys")
	if !IsMLDSA44ChangeKeyUnavailable(keyErr) {
		t.Fatal("the retry loop must return the missing-change-key error")
	}
	for _, err := range []error{nil, status.Error(codes.Unavailable, "daemon unavailable"), errors.New("Insufficient funds for send")} {
		if IsMLDSA44ChangeKeyUnavailable(err) {
			t.Errorf("retryable error %v was classified as a missing change key", err)
		}
	}
}

func TestChangeKeyRetryUsesRPCReason(t *testing.T) {
	rpcStatus, err := status.New(codes.FailedPrecondition, "different wording").WithDetails(
		&errdetails.ErrorInfo{Domain: "htnwallet", Reason: "MLDSA44_CHANGE_KEY_UNAVAILABLE"})
	if err != nil {
		t.Fatal(err)
	}
	wired := status.FromProto(rpcStatus.Proto()).Err()
	if !IsMLDSA44ChangeKeyUnavailable(wired) {
		t.Fatal("the daemon's change-key reason must survive RPC encoding and changes to the message")
	}

	messageOnly := status.Error(codes.FailedPrecondition, MLDSA44ChangeKeyUnavailable+": different wording")
	if IsMLDSA44ChangeKeyUnavailable(messageOnly) {
		t.Fatal("a status without the change-key reason should not stop retrying")
	}
	encoded := MLDSA44ChangeKeyRPCError(errors.New("different wording"))
	if status.Convert(encoded).Message() != "different wording" || !IsMLDSA44ChangeKeyUnavailable(encoded) {
		t.Fatalf("the RPC status lost its message or change-key reason: %v", encoded)
	}
}

func TestStandardMassRefusalStopsRetrying(t *testing.T) {
	for _, message := range []string{
		"the transaction spends 28 inputs and would have a mass of 134687, over the standard limit of 100000. It cannot be split",
		"the change of 999770000 sompi would take the transaction to a mass of 100136, over the standard limit of 100000. Send a smaller amount",
	} {
		if !IsStandardMassExceeded(status.Error(codes.Unknown, message)) {
			t.Errorf("an older daemon's over-mass refusal must stop the retry loop: %q", message)
		}
	}

	rpcStatus, err := status.New(codes.FailedPrecondition, "different wording").WithDetails(
		&errdetails.ErrorInfo{Domain: "htnwallet", Reason: "STANDARD_MASS_EXCEEDED"})
	if err != nil {
		t.Fatal(err)
	}
	wired := status.FromProto(rpcStatus.Proto()).Err()
	if !IsStandardMassExceeded(wired) || IsMLDSA44ChangeKeyUnavailable(wired) {
		t.Fatal("the daemon's over-mass reason must survive RPC encoding and stay distinct from the change-key reason")
	}
	encoded := StandardMassRPCError(errors.New("different wording"))
	if status.Convert(encoded).Message() != "different wording" || !IsStandardMassExceeded(encoded) {
		t.Fatalf("the RPC status lost its message or over-mass reason: %v", encoded)
	}
	if IsStandardMassExceeded(MLDSA44ChangeKeyRPCError(errors.New("x"))) {
		t.Fatal("a missing change key is not an over-mass refusal")
	}

	for _, err := range []error{
		nil,
		errors.New("over the standard limit of 100000"),
		status.Error(codes.Unknown, "invalid limit: over the standard limit of"),
		status.Error(codes.Unknown, "Insufficient funds for send"),
		status.Error(codes.Unavailable, "the transaction spends 28 inputs and would have a mass of 134687, over the standard limit of 100000."),
		status.Error(codes.FailedPrecondition, "the transaction spends 28 inputs and would have a mass of 134687, over the standard limit of 100000."),
	} {
		if IsStandardMassExceeded(err) {
			t.Errorf("error %v was classified as an over-mass refusal", err)
		}
	}
}
