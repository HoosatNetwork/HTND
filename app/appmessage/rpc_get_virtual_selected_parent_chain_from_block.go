package appmessage

// GetVirtualSelectedParentChainFromBlockRequestMessage is an appmessage corresponding to
// its respective RPC message
type GetVirtualSelectedParentChainFromBlockRequestMessage struct {
	baseMessage
	StartHash                     string
	IncludeAcceptedTransactionIDs bool
	// MaxAddedChainBlocks limits the number of added chain blocks in the response,
	// lowest first. 0 asks for no limit; the node's own maximum applies in any case.
	MaxAddedChainBlocks uint64
}

// Command returns the protocol command string for the message
func (msg *GetVirtualSelectedParentChainFromBlockRequestMessage) Command() MessageCommand {
	return CmdGetVirtualSelectedParentChainFromBlockRequestMessage
}

// NewGetVirtualSelectedParentChainFromBlockRequestMessage returns a instance of the message
func NewGetVirtualSelectedParentChainFromBlockRequestMessage(
	startHash string, includeAcceptedTransactionIDs bool,
) *GetVirtualSelectedParentChainFromBlockRequestMessage {
	return &GetVirtualSelectedParentChainFromBlockRequestMessage{
		StartHash:                     startHash,
		IncludeAcceptedTransactionIDs: includeAcceptedTransactionIDs,
	}
}

// AcceptedTransactionIDs is a part of the GetVirtualSelectedParentChainFromBlockResponseMessage and
// VirtualSelectedParentChainChangedNotificationMessage appmessages
type AcceptedTransactionIDs struct {
	AcceptingBlockHash     string
	AcceptedTransactionIDs []string
}

// GetVirtualSelectedParentChainFromBlockResponseMessage is an appmessage corresponding to
// its respective RPC message
type GetVirtualSelectedParentChainFromBlockResponseMessage struct {
	baseMessage
	RemovedChainBlockHashes []string
	AddedChainBlockHashes   []string
	AcceptedTransactionIDs  []*AcceptedTransactionIDs
	// Truncated is true when more added chain blocks follow AddedChainBlockHashes towards the virtual.
	Truncated bool

	Error *RPCError
}

// Command returns the protocol command string for the message
func (msg *GetVirtualSelectedParentChainFromBlockResponseMessage) Command() MessageCommand {
	return CmdGetVirtualSelectedParentChainFromBlockResponseMessage
}

// NewGetVirtualSelectedParentChainFromBlockResponseMessage returns a instance of the message
func NewGetVirtualSelectedParentChainFromBlockResponseMessage(removedChainBlockHashes,
	addedChainBlockHashes []string, acceptedTransactionIDs []*AcceptedTransactionIDs,
) *GetVirtualSelectedParentChainFromBlockResponseMessage {
	return &GetVirtualSelectedParentChainFromBlockResponseMessage{
		RemovedChainBlockHashes: removedChainBlockHashes,
		AddedChainBlockHashes:   addedChainBlockHashes,
		AcceptedTransactionIDs:  acceptedTransactionIDs,
	}
}
