package helpers

import (
	"github.com/MeteoraAg/damm-v2-go/common"
	"github.com/gagliardetto/solana-go"
)

// DeriveEventAuthorityPDA returns the program's event authority PDA, ["__event_authority"].
func DeriveEventAuthorityPDA() solana.PublicKey {
	seeds := [][]byte{[]byte("__event_authority")}
	address, _, err := solana.FindProgramAddress(seeds, solana.MustPublicKeyFromBase58(common.DammV2ProgramID))
	if err != nil {
		panic(err)
	}
	return address
}

// DerivePoolAuthorityPDA returns the pool authority PDA, ["pool_authority"].
func DerivePoolAuthorityPDA() solana.PublicKey {
	seeds := [][]byte{[]byte("pool_authority")}
	address, _, err := solana.FindProgramAddress(seeds, solana.MustPublicKeyFromBase58(common.DammV2ProgramID))
	if err != nil {
		panic(err)
	}
	return address
}

// DerivePositionPDA returns the position address for a position NFT mint, ["position", nft mint].
func DerivePositionPDA(positionNft solana.PublicKey) (solana.PublicKey, error) {
	seeds := [][]byte{[]byte("position"), positionNft.Bytes()}
	address, _, err := solana.FindProgramAddress(seeds, solana.MustPublicKeyFromBase58(common.DammV2ProgramID))
	if err != nil {
		return solana.PublicKey{}, err
	}
	return address, nil
}
