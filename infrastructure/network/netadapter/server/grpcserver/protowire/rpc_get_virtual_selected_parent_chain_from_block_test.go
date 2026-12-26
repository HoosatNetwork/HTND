package protowire

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// TestGetVirtualSelectedParentChainFromBlockTruncatedRoundTrips pins that the truncated response
// field (proto field 4) survives both standard protobuf and vtproto marshaling/unmarshaling,
// produces identical wire bytes, and is omitted on the wire when false.
func TestGetVirtualSelectedParentChainFromBlockTruncatedRoundTrips(t *testing.T) {
	// Verify raw file descriptor is valid and exposes field 4 as bool truncated.
	var fd descriptorpb.FileDescriptorProto
	if err := proto.Unmarshal([]byte(file_rpc_proto_rawDesc), &fd); err != nil {
		t.Fatalf("unmarshal file_rpc_proto_rawDesc: %+v", err)
	}
	msgDesc := (&GetVirtualSelectedParentChainFromBlockResponseMessage{}).ProtoReflect().Descriptor()
	fieldDesc := msgDesc.Fields().ByNumber(4)
	if fieldDesc == nil {
		t.Fatal("proto descriptor has no field 4 on GetVirtualSelectedParentChainFromBlockResponseMessage")
	}
	if fieldDesc.Name() != "truncated" || fieldDesc.Kind() != protoreflect.BoolKind {
		t.Fatalf("field 4 is %q (%s), want \"truncated\" (bool)", fieldDesc.Name(), fieldDesc.Kind())
	}

	for _, truncated := range []bool{false, true} {
		msg := appmessage.NewGetVirtualSelectedParentChainFromBlockResponseMessage(
			[]string{"removed-1"},
			[]string{"added-1", "added-2"},
			[]*appmessage.AcceptedTransactionIDs{
				{AcceptingBlockHash: "added-1", AcceptedTransactionIDs: []string{"tx-1"}},
			},
		)
		msg.Truncated = truncated

		// Standard protobuf round trip via FromAppMessage / ToAppMessage.
		got := roundTripOverTheWire(t, msg)
		if !reflect.DeepEqual(got, msg) {
			t.Fatalf("truncated=%v changed across the wire:\n got %+v\nwant %+v", truncated, got, msg)
		}

		// Verify standard protobuf and vtproto produce identical wire bytes and round-trip cleanly.
		wireMsg := &HoosatdMessage_GetVirtualSelectedParentChainFromBlockResponse{}
		if err := wireMsg.fromAppMessage(msg); err != nil {
			t.Fatalf("fromAppMessage: %+v", err)
		}
		pbResp := wireMsg.GetVirtualSelectedParentChainFromBlockResponse

		stdBytes, err := proto.Marshal(pbResp)
		if err != nil {
			t.Fatalf("proto.Marshal: %+v", err)
		}
		vtBytes, err := pbResp.MarshalVT()
		if err != nil {
			t.Fatalf("MarshalVT: %+v", err)
		}
		vtStrictBytes, err := pbResp.MarshalVTStrict()
		if err != nil {
			t.Fatalf("MarshalVTStrict: %+v", err)
		}
		if !bytes.Equal(stdBytes, vtBytes) || !bytes.Equal(stdBytes, vtStrictBytes) {
			t.Fatalf("truncated=%v wire bytes differ: std=%x vt=%x strict=%x",
				truncated, stdBytes, vtBytes, vtStrictBytes)
		}
		if pbResp.SizeVT() != len(stdBytes) {
			t.Fatalf("truncated=%v SizeVT()=%d, want %d", truncated, pbResp.SizeVT(), len(stdBytes))
		}

		// Field 4 varint tag is (4<<3)|0 = 0x20, value 0x01; omitted when false.
		hasTag := bytes.Contains(stdBytes, []byte{0x20, 0x01})
		if hasTag != truncated {
			t.Fatalf("truncated=%v wire bytes %x: contains field 4 tag = %v, want %v",
				truncated, stdBytes, hasTag, truncated)
		}

		var unmarshaledVT GetVirtualSelectedParentChainFromBlockResponseMessage
		if err := unmarshaledVT.UnmarshalVT(stdBytes); err != nil {
			t.Fatalf("UnmarshalVT: %+v", err)
		}
		if !pbResp.EqualVT(&unmarshaledVT) || unmarshaledVT.GetTruncated() != truncated {
			t.Fatalf("UnmarshalVT mismatch: got truncated=%v, want %v", unmarshaledVT.GetTruncated(), truncated)
		}

		var unmarshaledUnsafe GetVirtualSelectedParentChainFromBlockResponseMessage
		if err := unmarshaledUnsafe.UnmarshalVTUnsafe(stdBytes); err != nil {
			t.Fatalf("UnmarshalVTUnsafe: %+v", err)
		}
		if !pbResp.EqualVT(&unmarshaledUnsafe) || unmarshaledUnsafe.GetTruncated() != truncated {
			t.Fatalf("UnmarshalVTUnsafe mismatch: got truncated=%v, want %v", unmarshaledUnsafe.GetTruncated(), truncated)
		}

		cloned := pbResp.CloneVT()
		if !pbResp.EqualVT(cloned) || cloned.GetTruncated() != truncated {
			t.Fatalf("CloneVT mismatch: got truncated=%v, want %v", cloned.GetTruncated(), truncated)
		}
	}

	// Changing Truncated alone must make EqualVT return false.
	a := &GetVirtualSelectedParentChainFromBlockResponseMessage{Truncated: false}
	b := &GetVirtualSelectedParentChainFromBlockResponseMessage{Truncated: true}
	if a.EqualVT(b) {
		t.Fatal("EqualVT returned true for responses differing only in Truncated")
	}
}
