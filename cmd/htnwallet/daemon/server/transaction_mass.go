package server

import (
	"strconv"

	"github.com/kaspanet/go-secp256k1"
	"github.com/pkg/errors"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet/serialization"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/txscript"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
	"github.com/HoosatNetwork/HTND/v2/domain/miningmanager/mempool"
	"github.com/HoosatNetwork/HTND/v2/util"
	"github.com/HoosatNetwork/HTND/v2/util/txmass"
)

func checkedIntFromUint64(value uint64) (int, error) {
	parsedValue, err := strconv.ParseInt(strconv.FormatUint(value, 10), 10, 64)
	if err != nil {
		return 0, err
	}
	return int(parsedValue), nil
}

func checkedUint32FromInt(value int) (uint32, error) {
	parsedValue, err := strconv.ParseUint(strconv.Itoa(value), 10, 32)
	if err != nil {
		return 0, err
	}
	return uint32(parsedValue), nil
}

// minimumRelayFee returns the least fee, in sompi, that nodes relay a transaction of the given signed
// mass for: the same rule as the mempool's, at its default minimum relay fee (sompi per 1000 mass).
func (s *server) minimumRelayFee(mass uint64) uint64 {
	return minimumRelayFee(s.params, mass)
}

func minimumRelayFee(params *dagconfig.Params, mass uint64) uint64 {
	rate := uint64(mempool.DefaultConfig(params).MinimumRelayTransactionFee)
	fee := mass * rate / 1000
	if fee == 0 && rate > 0 {
		fee = rate
	}
	return fee
}

// isDust reports whether an output of value sompi to address is below the mempool's dust threshold at
// its default minimum relay fee (603 sompi for a P2SH output): the same rule as the mempool's
// IsTransactionOutputDust.
func (s *server) isDust(address util.Address, value uint64) (bool, error) {
	scriptPublicKey, err := txscript.PayToAddrScript(address)
	if err != nil {
		return false, err
	}
	if txscript.IsUnspendable(scriptPublicKey.Script) {
		return true, nil
	}
	size := txmass.TransactionOutputEstimatedSerializedSize(
		&externalapi.DomainTransactionOutput{Value: value, ScriptPublicKey: scriptPublicKey}) + 148
	return value*1000/(3*size) < uint64(mempool.DefaultConfig(s.params).MinimumRelayTransactionFee), nil
}

// requireStandardMass returns the parsed transaction or an error if, once signed, it would
// exceed MaximumStandardTransactionMass.
//
// The wallet used to split such a transaction into several that each moved part of the inputs to the
// change address, plus a merge transaction spending their outputs to pay the destination. The merge
// transaction spends outputs of transactions that are still unconfirmed, and nodes no longer accept or
// relay a transaction with an input younger than their minimum input age (mempool.Config.
// InputMinAgeDAAScore, 1000 DAA score units by default), let alone an unconfirmed one: the splits
// would go out and the payment would not. A send that needs more inputs than fit in one standard
// transaction is refused instead, before anything is broadcast.
func (s *server) requireStandardMass(transactionBytes []byte) (*serialization.PartiallySignedTransaction, error) {
	transaction, err := serialization.DeserializePartiallySignedTransaction(transactionBytes)
	if err != nil {
		return nil, err
	}
	mass, err := s.estimateMassAfterSignatures(transaction)
	if err != nil {
		return nil, err
	}
	if err := checkStandardMass(len(transaction.Tx.Inputs), mass); err != nil {
		return nil, err
	}
	return transaction, nil
}

type standardMassError struct{ error }

func checkStandardMass(inputCount int, mass uint64) error {
	if mass > mempool.MaximumStandardTransactionMass {
		return standardMassError{errors.Errorf("the transaction spends %d inputs and would have a mass of %d, over the "+
			"standard limit of %d. It cannot be split into chained transactions, because nodes do not "+
			"accept inputs younger than %d DAA score units. Consolidate the wallet's coins first "+
			"(for example with auto-compound), wait for the consolidated coins to reach that age, and "+
			"send again, or send a smaller amount",
			inputCount, mass, mempool.MaximumStandardTransactionMass, inputMinAgeDAAScore)}
	}
	return nil
}

func (s *server) estimateMassAfterSignatures(transaction *serialization.PartiallySignedTransaction) (uint64, error) {
	return estimateMassAfterSignatures(s.txMassCalculator, s.keysFile.ECDSA, s.keysFile.MinimumSignatures, transaction)
}

// PaymentFee returns the fee the wallet daemon pays for a payment-only transaction (a compound, or a send
// without change): feePerInput per input, or the relay minimum for the transaction's signed mass if that is
// more. A client that signs what the daemon returns can check the fee against it without trusting the daemon.
func PaymentFee(params *dagconfig.Params, ecdsa bool, minimumSignatures uint32,
	transaction *serialization.PartiallySignedTransaction,
) (uint64, error) {
	calculator := txmass.NewCalculator(params.MassPerTxByte, params.MassPerScriptPubKeyByte, params.MassPerSigOp)
	mass, err := estimateMassAfterSignatures(calculator, ecdsa, minimumSignatures, transaction)
	if err != nil {
		return 0, err
	}
	return max(feePerInput*uint64(len(transaction.Tx.Inputs)), minimumRelayFee(params, mass)), nil
}

func estimateMassAfterSignatures(calculator *txmass.Calculator, ecdsa bool, minimumSignatures uint32,
	transaction *serialization.PartiallySignedTransaction,
) (uint64, error) {
	transaction = transaction.Clone()
	var signatureSize uint64
	if ecdsa {
		signatureSize = secp256k1.SerializedECDSASignatureSize
	} else {
		signatureSize = secp256k1.SerializedSchnorrSignatureSize
	}

	for i, input := range transaction.PartiallySignedInputs {
		if libhtnwallet.IsMLDSA44Input(input) {
			// The signer stores the signature and the public key together; see
			// libhtnwallet.MLDSA44SignatureWithPublicKeySize. A single-sig input has one pair; a
			// multisig one is extracted with its first MinimumSignatures signatures.
			for j := 0; j < len(input.PubKeySignaturePairs) && uint64(j) < uint64(max(input.MinimumSignatures, 1)); j++ {
				input.PubKeySignaturePairs[j].Signature = make([]byte, libhtnwallet.MLDSA44SignatureWithPublicKeySize)
			}
			transaction.Tx.Inputs[i].SigOpCount = byte(len(input.PubKeySignaturePairs))
			continue
		}
		for j, pubKeyPair := range input.PubKeySignaturePairs {
			index, err := checkedUint32FromInt(j)
			if err != nil {
				return 0, err
			}
			if index >= minimumSignatures {
				break
			}
			pubKeyPair.Signature = make([]byte, signatureSize+1) // +1 for SigHashType
		}
		transaction.Tx.Inputs[i].SigOpCount = byte(len(input.PubKeySignaturePairs))
	}

	transactionWithSignatures, err := libhtnwallet.ExtractTransactionDeserialized(transaction, ecdsa)
	if err != nil {
		return 0, err
	}

	return calculator.CalculateTransactionMass(transactionWithSignatures), nil
}
