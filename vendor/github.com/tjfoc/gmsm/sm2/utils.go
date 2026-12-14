package sm2

import (
	"encoding/asn1"
	"math/big"
)

func Decompress(a []byte) *PublicKey {
	var aa, xx, xx3 sm2P256FieldElement

	P256Sm2()
