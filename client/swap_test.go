package client

import (
	"context"
	"errors"
	"testing"

	"github.com/gagliardetto/solana-go"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
	"github.com/MeteoraAg/damm-v2-go/quote"
)

func TestSwapRejectsBadMode(t *testing.T) {
	c, err := NewDammClient("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Swap(context.Background(), SwapParams{SwapMode: quote.ExactOut + 1, Amount: 1})
	if !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("err = %v, want ErrInvalidParams", err)
	}
}

// TestBuildSwapAccounts checks the referral slot and that the instructions sysvar is
// appended as remaining account 0 only for a rate-limited swap.
func TestBuildSwapAccounts(t *testing.T) {
	tok := &poolTokens{
		pool:     &cp_amm.Pool{TokenAMint: key(1), TokenBMint: key(2), TokenAVault: key(3), TokenBVault: key(4)},
		programA: solana.TokenProgramID, programB: solana.Token2022ProgramID,
		ataA: key(5), ataB: key(6),
	}
	referral := key(7)
	cases := []struct {
		name        string
		p           SwapParams
		wantLen     int
		wantRef     solana.PublicKey
		wantRefMut  bool
		input, outp solana.PublicKey
	}{
		{"plain", SwapParams{Pool: key(8), Owner: key(9), AToB: true}, 14, cp_amm.ProgramID, false, key(5), key(6)},
		{"rate limited", SwapParams{Pool: key(8), Owner: key(9), RateLimited: true}, 15, cp_amm.ProgramID, false, key(6), key(5)},
		{"referral", SwapParams{Pool: key(8), Owner: key(9), ReferralTokenAccount: &referral}, 14, referral, true, key(6), key(5)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ix, err := buildSwap(c.p, tok)
			if err != nil {
				t.Fatal(err)
			}
			acc := ix.Accounts()
			if len(acc) != c.wantLen {
				t.Fatalf("%d accounts, want %d", len(acc), c.wantLen)
			}
			if !acc[2].PublicKey.Equals(c.input) || !acc[3].PublicKey.Equals(c.outp) {
				t.Errorf("input/output = %s/%s, want %s/%s", acc[2].PublicKey, acc[3].PublicKey, c.input, c.outp)
			}
			if !acc[11].PublicKey.Equals(c.wantRef) || acc[11].IsWritable != c.wantRefMut {
				t.Errorf("referral slot = %s writable %v", acc[11].PublicKey, acc[11].IsWritable)
			}
			if !acc[9].PublicKey.Equals(solana.TokenProgramID) || !acc[10].PublicKey.Equals(solana.Token2022ProgramID) {
				t.Errorf("token programs = %s, %s", acc[9].PublicKey, acc[10].PublicKey)
			}
			if c.wantLen == 15 {
				last := acc[14]
				if !last.PublicKey.Equals(solana.SysVarInstructionsPubkey) || last.IsWritable || last.IsSigner {
					t.Errorf("remaining account 0 = %+v, want read-only instructions sysvar", last)
				}
			}
		})
	}
}

func key(b byte) solana.PublicKey { return solana.PublicKey{b} }
