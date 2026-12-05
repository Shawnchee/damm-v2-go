package instructions

import (
	"bytes"
	"testing"

	"github.com/gagliardetto/solana-go"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
	"github.com/MeteoraAg/damm-v2-go/helpers"
)

// TestClaimPositionFeeMatchesGenerated checks the original builder gives the same accounts,
// flags and data as the generated one the client uses.
func TestClaimPositionFeeMatchesGenerated(t *testing.T) {
	k := func(b byte) solana.PublicKey { return solana.PublicKey{b} }
	old := ClaimPositionFee(k(1), k(2), k(3), k(4), k(5), k(6), k(7), k(8), solana.TokenProgramID, solana.Token2022ProgramID, k(9), k(10))
	gen, err := cp_amm.NewClaimPositionFeeInstructionBuilder().
		SetPoolAuthorityAccount(helpers.DerivePoolAuthorityPDA()).
		SetPoolAccount(k(1)).
		SetPositionAccount(k(2)).
		SetTokenAAccountAccount(k(3)).
		SetTokenBAccountAccount(k(4)).
		SetTokenAVaultAccount(k(5)).
		SetTokenBVaultAccount(k(6)).
		SetTokenAMintAccount(k(7)).
		SetTokenBMintAccount(k(8)).
		SetPositionNftAccountAccount(k(9)).
		SetSignerAccount(k(10)).
		SetTokenAProgramAccount(solana.TokenProgramID).
		SetTokenBProgramAccount(solana.Token2022ProgramID).
		SetEventAuthorityAccount(helpers.DeriveEventAuthorityPDA()).
		SetProgramAccount(cp_amm.ProgramID).
		ValidateAndBuild()
	if err != nil {
		t.Fatal(err)
	}
	if !old.ProgramID().Equals(gen.ProgramID()) {
		t.Errorf("program %s, generated %s", old.ProgramID(), gen.ProgramID())
	}
	oa, ga := old.Accounts(), gen.Accounts()
	if len(oa) != len(ga) {
		t.Fatalf("%d accounts, generated %d", len(oa), len(ga))
	}
	for i := range oa {
		if *oa[i] != *ga[i] {
			t.Errorf("account %d: %+v, generated %+v", i, *oa[i], *ga[i])
		}
	}
	od, err := old.Data()
	if err != nil {
		t.Fatal(err)
	}
	gd, err := gen.Data()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(od, gd) {
		t.Errorf("data %x, generated %x", od, gd)
	}
}
