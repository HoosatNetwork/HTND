package protowire

import (
	"bytes"
	"math"
	"reflect"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	wire "google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// hasField reports whether a marshaled message carries the given field number.
func hasField(t *testing.T, b []byte, number wire.Number) bool {
	t.Helper()
	found := false
	for len(b) > 0 {
		fieldNumber, fieldType, n := wire.ConsumeTag(b)
		if n < 0 {
			t.Fatalf("bad tag in %x", b)
		}
		b = b[n:]
		m := wire.ConsumeFieldValue(fieldNumber, fieldType, b)
		if m < 0 {
			t.Fatalf("bad field %d in %x", fieldNumber, b)
		}
		b = b[m:]
		found = found || fieldNumber == number
	}
	return found
}

// TestGetVirtualSelectedParentChainFromBlockMaxAddedChainBlocksRoundTrips pins that the request field
// maxAddedChainBlocks (proto field 3) survives FromAppMessage and ToAppMessage, that standard protobuf
// and vtproto write the same bytes and read the same value back, and that the field is left off the
// wire when it is 0, which is how a request from an older client looks.
func TestGetVirtualSelectedParentChainFromBlockMaxAddedChainBlocksRoundTrips(t *testing.T) {
	fieldDesc := (&GetVirtualSelectedParentChainFromBlockRequestMessage{}).ProtoReflect().Descriptor().Fields().ByNumber(3)
	if fieldDesc == nil || fieldDesc.Name() != "maxAddedChainBlocks" || fieldDesc.Kind() != protoreflect.Uint64Kind {
		t.Fatalf("field 3 of the request is %v, want uint64 maxAddedChainBlocks", fieldDesc)
	}

	for _, maxAdded := range []uint64{0, 1, 127, 128, 10_000, math.MaxUint32, math.MaxUint64} {
		message := appmessage.NewGetVirtualSelectedParentChainFromBlockRequestMessage("start-hash", true)
		message.MaxAddedChainBlocks = maxAdded

		if got := roundTripOverTheWire(t, message); !reflect.DeepEqual(got, message) {
			t.Fatalf("maxAddedChainBlocks=%d changed across the wire:\n got %+v\nwant %+v", maxAdded, got, message)
		}

		wireMessage := &HoosatdMessage_GetVirtualSelectedParentChainFromBlockRequest{}
		if err := wireMessage.fromAppMessage(message); err != nil {
			t.Fatalf("fromAppMessage: %+v", err)
		}
		request := wireMessage.GetVirtualSelectedParentChainFromBlockRequest

		standardBytes, err := proto.Marshal(request)
		if err != nil {
			t.Fatalf("proto.Marshal: %+v", err)
		}
		vtBytes, err := request.MarshalVT()
		if err != nil {
			t.Fatalf("MarshalVT: %+v", err)
		}
		if !bytes.Equal(standardBytes, vtBytes) || request.SizeVT() != len(standardBytes) {
			t.Fatalf("maxAddedChainBlocks=%d: standard %x, vtproto %x, SizeVT %d",
				maxAdded, standardBytes, vtBytes, request.SizeVT())
		}
		if hasField(t, standardBytes, 3) != (maxAdded != 0) {
			t.Fatalf("maxAddedChainBlocks=%d: field 3 on the wire = %t", maxAdded, hasField(t, standardBytes, 3))
		}

		var viaVT GetVirtualSelectedParentChainFromBlockRequestMessage
		if err := viaVT.UnmarshalVT(standardBytes); err != nil {
			t.Fatalf("UnmarshalVT: %+v", err)
		}
		var viaStandard GetVirtualSelectedParentChainFromBlockRequestMessage
		if err := proto.Unmarshal(vtBytes, &viaStandard); err != nil {
			t.Fatalf("proto.Unmarshal: %+v", err)
		}
		if viaVT.GetMaxAddedChainBlocks() != maxAdded || viaStandard.GetMaxAddedChainBlocks() != maxAdded ||
			!request.EqualVT(&viaVT) || !request.CloneVT().EqualVT(request) {
			t.Fatalf("maxAddedChainBlocks=%d read back as %d (vtproto) and %d (standard)",
				maxAdded, viaVT.GetMaxAddedChainBlocks(), viaStandard.GetMaxAddedChainBlocks())
		}
	}
}
